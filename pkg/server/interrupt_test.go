package server

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/api"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-core/pkg/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An interrupt (Ctrl+C) shuts the server down through its own path, where
// the pipeline runs and the processes they started stop.
func TestServeHTTP_AnInterruptShutsTheServerDown(t *testing.T) {
	origListen, origStore, origStop := listenAndServeFn, storage.NewDatatugStore, stopPipelineRuns
	t.Cleanup(func() {
		listenAndServeFn, storage.NewDatatugStore, stopPipelineRuns = origListen, origStore, origStop
		api.ConfigureSecureSession(secureread.Session{}, nil, api.Capabilities{})
	})
	stopped := make(chan struct{})
	stopPipelineRuns = func(context.Context) error { close(stopped); return nil }
	closed := make(chan struct{})
	listening := make(chan struct{})
	listenAndServeFn = func(srv *http.Server) error {
		var once sync.Once
		srv.RegisterOnShutdown(func() { once.Do(func() { close(closed) }) })
		close(listening)
		<-closed
		return http.ErrServerClosed
	}
	interrupt, cancel := context.WithCancel(context.Background())
	s := NewHttpServer()
	s.Interrupt = interrupt
	served := make(chan error, 1)
	go func() {
		served <- s.ServeHTTP(map[string]string{}, "localhost", 8989, unrestrictedTestSession(t), api.Capabilities{})
	}()
	<-listening
	cancel()
	select {
	case err := <-served:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not shut down")
	}
	<-stopped

	// Shutdown stops the runs too, and says when they did not stop.
	stopPipelineRuns = func(context.Context) error { return errors.New("still running") }
	assert.ErrorContains(t, s.Shutdown(context.Background()), "still running")
}

// A server that stopped on its own does not shut down on a later interrupt.
func TestWatchInterruptAfterTheServerStopped(t *testing.T) {
	done := make(chan struct{})
	close(done)
	watchInterrupt(context.Background(), done, func() { t.Fatal("shut down after the server stopped") })
}
