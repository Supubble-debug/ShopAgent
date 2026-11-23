package agent

import (
	"context"
	"io"

	"github.com/LYP-leo/xzxg-shop/backend/src/imagevector"
)

// Optional internal dependency seams. Production defaults remain the existing
// embedder/MinIO implementations; tests use in-memory objects and fake vectors.
type imageToolDependencies struct {
	Embedder   imagevector.Embedder
	ReadObject func(context.Context, string) (io.ReadCloser, error)
}
