package server

import (
	"context"
	"io"
)

// Suppress WriterTo and ReaderFrom shortcuts: they can ignore the caller's
// bounded buffer and bypass the cancellation check on each source read.
type portableZIPReader struct {
	ctx context.Context
	src io.Reader
}

func (r portableZIPReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

type portableZIPWriter struct {
	io.Writer
}

func copyPortableZIPEntry(ctx context.Context, dst io.Writer, src io.Reader, buffer []byte) (int64, error) {
	n, err := io.CopyBuffer(portableZIPWriter{dst}, portableZIPReader{ctx: ctx, src: src}, buffer)
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	return n, err
}
