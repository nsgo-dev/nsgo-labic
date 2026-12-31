package server

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// countServed adds bytes that the control plane sent of a package. They are measured.
func (s *Server) countServed(ctx context.Context, build store.Build, bytes int64) {
	s.countDownload(ctx, build, bytes, 0)
}

// countLink adds the size of a package for which a link to the bucket was made. It is an estimate: the bucket does not tell the control plane how often a link was used before it ended.
func (s *Server) countLink(ctx context.Context, build store.Build, artifact store.BuildArtifact) {
	s.countDownload(ctx, build, 0, artifact.Size)
}

// countDownload never fails a download, because the count only decides about new packages.
func (s *Server) countDownload(ctx context.Context, build store.Build, served, linked int64) {
	if served == 0 && linked == 0 {
		return
	}
	if err := s.store.AddPackageDownload(context.WithoutCancel(ctx), build.WorkspaceID, buildPeriodStart(s.now()), served, linked); err != nil {
		slog.ErrorContext(ctx, "count a package download failed", "build", build.ID, "error", err)
	}
}

// countingWriter counts the bytes of an answer.
type countingWriter struct {
	http.ResponseWriter
	bytes int64
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the connection.
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
