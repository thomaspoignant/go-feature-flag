package store

import (
	"context"
	"fmt"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// configMapStore is a key of a Kubernetes ConfigMap. The revision is the resourceVersion, so a change of another key is
// also a conflict. The service account needs the verbs get and update.
type configMapStore struct {
	client               kubernetes.Interface
	namespace, name, key string
}

func newConfigMapFromConf(conf retrieverconf.RetrieverConf) (guard.Store, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	return newConfigMap(cfg, conf.Namespace, conf.ConfigMap, conf.Key)
}

func newConfigMap(cfg *rest.Config, namespace, name, key string) (guard.Store, error) {
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &configMapStore{client: client, namespace: namespace, name: name, key: key}, nil
}

func (s *configMapStore) get(ctx context.Context) (*corev1.ConfigMap, error) {
	configMap, err := s.client.CoreV1().ConfigMaps(s.namespace).Get(ctx, s.name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("unable to read the config map %s/%s: %w", s.namespace, s.name, err)
	}
	if _, ok := configMap.Data[s.key]; !ok {
		return nil, fmt.Errorf("no key %s in the config map %s/%s", s.key, s.namespace, s.name)
	}
	return configMap, nil
}

func (s *configMapStore) Read(ctx context.Context) ([]byte, string, error) {
	configMap, err := s.get(ctx)
	if err != nil {
		return nil, "", err
	}
	return []byte(configMap.Data[s.key]), configMap.ResourceVersion, nil
}

func (s *configMapStore) Write(ctx context.Context, content []byte, revision, _ string) error {
	configMap, err := s.get(ctx)
	if err != nil {
		return err
	}
	if revision == "" || configMap.ResourceVersion != revision {
		return guard.ErrConflict
	}
	configMap.Data[s.key] = string(content)
	// The API server refuses the update if the resourceVersion is not the current one.
	_, err = s.client.CoreV1().ConfigMaps(s.namespace).Update(ctx, configMap, metav1.UpdateOptions{})
	if apierrors.IsConflict(err) {
		return guard.ErrConflict
	}
	if err != nil {
		return fmt.Errorf("unable to update the config map %s/%s: %w", s.namespace, s.name, err)
	}
	return nil
}
