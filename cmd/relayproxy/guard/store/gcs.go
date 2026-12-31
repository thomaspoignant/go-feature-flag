package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"cloud.google.com/go/storage"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

// gcsStore is an object of a Google Cloud Storage bucket. The revision is its generation.
type gcsStore struct {
	object *storage.ObjectHandle
}

func newGCS(ctx context.Context, bucket, object string, options ...option.ClientOption) (guard.Store, error) {
	client, err := storage.NewClient(ctx, options...)
	if err != nil {
		return nil, err
	}
	return &gcsStore{object: client.Bucket(bucket).Object(object)}, nil
}

func (s *gcsStore) Read(ctx context.Context) ([]byte, string, error) {
	reader, err := s.object.NewReader(ctx)
	if err != nil {
		return nil, "", s.failed("read", err)
	}
	defer func() { _ = reader.Close() }()
	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, "", s.failed("read", err)
	}
	return content, strconv.FormatInt(reader.Attrs.Generation, 10), nil
}

func (s *gcsStore) Write(ctx context.Context, content []byte, revision, _ string) error {
	generation, err := strconv.ParseInt(revision, 10, 64)
	if err != nil || generation <= 0 {
		return guard.ErrConflict // not a revision returned by Read
	}
	// A new generation does not inherit the properties of the previous one.
	attrs, err := s.object.Attrs(ctx)
	if err != nil {
		return s.failed("write", err)
	}
	if attrs.Generation != generation {
		return guard.ErrConflict
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // drops the upload if it is not complete
	w := s.object.If(storage.Conditions{GenerationMatch: generation}).NewWriter(ctx)
	w.ChunkSize = 0 // one request
	w.ContentType, w.CacheControl, w.Metadata = attrs.ContentType, attrs.CacheControl, attrs.Metadata
	if _, err := w.Write(content); err != nil {
		return s.failed("write", err)
	}
	return s.failed("write", w.Close())
}

func (s *gcsStore) failed(action string, err error) error {
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[*googleapi.Error](err); ok && apiErr.Code == http.StatusPreconditionFailed {
		return guard.ErrConflict
	}
	return fmt.Errorf("unable to %s gs://%s/%s: %w", action, s.object.BucketName(), s.object.ObjectName(), err)
}
