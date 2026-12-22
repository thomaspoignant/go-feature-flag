package gcstorageretriever

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

// Retriever is a configuration struct for a Google Cloud Storage retriever.
type Retriever struct {
	// Bucket is the name of your Google Cloud Storage Bucket.
	Bucket string

	// Object is the name of your file in your bucket.
	Object string

	// Options are Google Cloud Api options needed for downloading
	// your feature flag configuration file.
	Options []option.ClientOption

	// Internal field used to cache the file data.
	cache []byte

	// Internal MD5 hash of the cached object, as reported by GCS (used as a change marker only)
	md5 []byte

	// Internal field used to fetch metadata of the file.
	obj *storage.ObjectHandle
}

func (retriever *Retriever) SetOptions(options []option.ClientOption) {
	retriever.Options = options
}

// Retrieve is the function in charge of fetching the flag configuration.
func (retriever *Retriever) Retrieve(ctx context.Context) (content []byte, err error) {
	if retriever.obj == nil {
		// Create GC Storage Client.
		client, err := storage.NewClient(ctx, retriever.Options...)
		if err != nil {
			return nil, err
		}

		// Construct Object.
		retriever.obj = client.Bucket(retriever.Bucket).Object(retriever.Object)
	}

	// Fetch the metadata of the remote file.
	attrs, err := retriever.obj.Attrs(ctx)
	if err != nil {
		return nil, err
	}

	// When local and remote hashes match, return cached data.
	// GCS reports no MD5 for composite objects, so those are always downloaded.
	if len(attrs.MD5) > 0 && bytes.Equal(attrs.MD5, retriever.md5) {
		return retriever.cache, nil
	}

	// When cache is outdated download file and create Reader to read from it.
	reader, err := retriever.obj.NewReader(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()

	// Read all contents from the Reader.
	content, err = io.ReadAll(reader)
	if err != nil {
		return nil,
			fmt.Errorf(
				"unable to read from GCP Object %s in Bucket %s, error: %s",
				retriever.Bucket,
				retriever.Object,
				err,
			)
	}

	// Update Cache along with the hash reported by GCS for the object we fetched the metadata of.
	// If the object changed in between, the hashes will differ on the next call and we will download it again.
	retriever.cache = content
	retriever.md5 = attrs.MD5

	return content, nil
}
