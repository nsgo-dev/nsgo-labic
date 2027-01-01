package store

import (
	"net"
	"testing"
	"time"
)

func TestWaitForPostgres(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	dsn := "postgres://user@" + addr + "/app?sslmode=disable"

	start := time.Now()
	if _, err := WaitForPostgres(t.Context(), dsn, 600*time.Millisecond); err == nil || time.Since(start) < 600*time.Millisecond {
		t.Errorf("gave up after %v: %v", time.Since(start), err)
	}
	start = time.Now()
	if _, err := WaitForPostgres(t.Context(), "postgres://user@127.0.0.1/app?sslmode=wrong", time.Minute); err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("a wrong setting took %v: %v", time.Since(start), err)
	}

	// The database comes up while the server waits.
	came := make(chan struct{})
	go func() {
		time.Sleep(700 * time.Millisecond)
		late, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			close(came)
			return
		}
		defer late.Close()
		if conn, err := late.Accept(); err == nil {
			conn.Close()
		}
		close(came)
	}()
	_, _ = WaitForPostgres(t.Context(), dsn, 5*time.Second)
	select {
	case <-came:
	case <-time.After(time.Second):
		t.Error("it did not try again once the database came up")
	}
}
