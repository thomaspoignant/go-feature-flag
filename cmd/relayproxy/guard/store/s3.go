package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
)

// s3Store is an object of a S3 bucket. The revision is its ETag.
type s3Store struct {
	client      *s3.Client
	bucket, key string
}

func newS3FromConf(ctx context.Context, conf retrieverconf.RetrieverConf) (guard.Store, error) {
	if conf.Item == "" {
		return nil, fmt.Errorf("%w: the S3 retriever merges the files of a folder, set item to use a single file",
			ErrReadOnly)
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = conf.PathStyle })
	return &s3Store{client: client, bucket: conf.Bucket, key: conf.Item}, nil
}

func (s *s3Store) Read(ctx context.Context) ([]byte, string, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(s.key)})
	if err != nil {
		return nil, "", fmt.Errorf("unable to read s3://%s/%s: %w", s.bucket, s.key, err)
	}
	defer func() { _ = out.Body.Close() }()
	content, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, "", fmt.Errorf("unable to read s3://%s/%s: %w", s.bucket, s.key, err)
	}
	return content, aws.ToString(out.ETag), nil
}

func (s *s3Store) Write(ctx context.Context, content []byte, revision, _ string) error {
	if revision == "" {
		return guard.ErrConflict // an empty condition would be ignored
	}
	// A new version does not inherit the properties of the previous one.
	head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(s.key)})
	if err != nil {
		return fmt.Errorf("unable to write s3://%s/%s: %w", s.bucket, s.key, err)
	}
	if aws.ToString(head.ETag) != revision {
		return guard.ErrConflict
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(s.key), Body: bytes.NewReader(content),
		IfMatch: aws.String(revision), ContentType: head.ContentType, CacheControl: head.CacheControl,
		Metadata: head.Metadata, ServerSideEncryption: head.ServerSideEncryption, SSEKMSKeyId: head.SSEKMSKeyId,
	})
	if httpErr, ok := errors.AsType[*awshttp.ResponseError](err); ok {
		switch httpErr.HTTPStatusCode() {
		case http.StatusPreconditionFailed, http.StatusConflict:
			return guard.ErrConflict
		}
	}
	if err != nil {
		return fmt.Errorf("unable to write s3://%s/%s: %w", s.bucket, s.key, err)
	}
	return nil
}
