// Package store reads and writes the flag file where the retriever reads it. Every write is a compare-and-swap: a
// change made by somebody else since the file was read is never overwritten.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
)

// ErrReadOnly is returned by New when the flag file can't be written where it is.
var ErrReadOnly = errors.New("a guarded rollout can't write its flag file")

// New returns the store of the file read by a retriever. The clients are created here, the file is not read.
func New(conf retrieverconf.RetrieverConf) (guard.Store, error) {
	if err := conf.IsValid(); err != nil {
		return nil, err
	}
	timeout := retrieverconf.DefaultRetrieverConfig.Timeout
	if conf.Timeout != 0 {
		timeout = time.Duration(conf.Timeout) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch conf.Kind {
	case retrieverconf.FileRetriever:
		return NewFile(conf.Path), nil
	case retrieverconf.S3Retriever:
		return newS3FromConf(ctx, conf)
	case retrieverconf.GitHubRetriever:
		return newGitHub(conf, timeout), nil
	case retrieverconf.KubernetesRetriever:
		return newConfigMapFromConf(conf)
	case retrieverconf.GoogleStorageRetriever:
		return newGCS(context.Background(), conf.Bucket, conf.Object)
	case retrieverconf.HTTPRetriever:
		return nil, fmt.Errorf("%w: a file served over HTTP is read-only, use one of file, s3, github, configmap or "+
			"googleStorage", ErrReadOnly)
	default:
		return nil, fmt.Errorf("%w: the retriever %q is not supported, use one of file, s3, github, configmap or "+
			"googleStorage", ErrReadOnly, conf.Kind)
	}
}
