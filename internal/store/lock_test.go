package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPostgresServerLock(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	lock, err := st.LockServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.LockServer(ctx); !errors.Is(err, ErrServerRunning) {
		t.Fatalf("a second lock = %v", err)
	}
	// The lock survives several checks of its connection.
	select {
	case <-lock.Lost():
		t.Fatal("the lock was lost")
	case <-time.After(lockCheck + time.Second):
	}
	lock.Release()

	// The database needs a moment to notice that a connection ended.
	retake := func() *ServerLock {
		t.Helper()
		for range 50 {
			if lock, err := st.LockServer(ctx); !errors.Is(err, ErrServerRunning) {
				if err != nil {
					t.Fatal(err)
				}
				return lock
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("the lock stayed after its connection")
		return nil
	}
	lock = retake()
	if _, err := st.pool.Exec(ctx, `select pg_terminate_backend(pid) from pg_locks where locktype = 'advisory' and objid = $1`, serverLock); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lock.Lost():
	case <-time.After(lockCheck):
		t.Fatal("a broken connection was not noticed at once")
	}
	lock = retake()
	lock.Release()
}

func TestCompareSchema(t *testing.T) {
	names := []string{"001_a.sql", "002_b.sql"}
	for _, tc := range []struct {
		applied []string
		current bool
		known   bool
	}{
		{nil, false, true},
		{[]string{"001_a.sql"}, false, true},
		{names, true, true},
		{[]string{"001_a.sql", "002_b.sql", "003_c.sql"}, false, false},
	} {
		schema := compareSchema(names, tc.applied)
		if (schema.Current() == nil) != tc.current || (schema.known() == nil) != tc.known {
			t.Errorf("%v: %+v, %v", tc.applied, schema, schema.Current())
		}
	}
}
