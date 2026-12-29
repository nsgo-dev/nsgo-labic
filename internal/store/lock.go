package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// serverLock marks the one control plane process of a database.
const serverLock = 727002

// lockCheck is how often the lock is confirmed. A process notices a silent connection within twice this time, before the database gives the lock away.
const lockCheck = 5 * time.Second

// ErrServerRunning reports a control plane that already uses the database.
var ErrServerRunning = errors.New("another control plane uses this database")

// ServerLock is held by a control plane for as long as it runs. It belongs to a connection of its own, so a crash gives it up. That needs a direct connection: a pooler in transaction mode shares sessions.
type ServerLock struct {
	conn *pgx.Conn
	stop context.CancelFunc
	lost chan struct{}
}

// LockServer takes the lock, or returns ErrServerRunning.
func (p *Postgres) LockServer(ctx context.Context) (*ServerLock, error) {
	conn, err := pgx.ConnectConfig(ctx, p.pool.Config().ConnConfig)
	if err != nil {
		return nil, err
	}
	held := false
	// The database drops a silent connection after 25 seconds instead of hours.
	_, err = conn.Exec(ctx, `set tcp_keepalives_idle = 10; set tcp_keepalives_interval = 5; set tcp_keepalives_count = 3`)
	if err == nil {
		err = conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, serverLock).Scan(&held)
	}
	if err == nil && !held {
		err = ErrServerRunning
	}
	if err != nil {
		conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	watch, stop := context.WithCancel(context.WithoutCancel(ctx))
	lock := &ServerLock{conn: conn, stop: stop, lost: make(chan struct{})}
	go lock.watch(watch)
	return lock, nil
}

// Lost is closed when the lock is gone. The process must then stop at once, because another one can take over.
func (l *ServerLock) Lost() <-chan struct{} { return l.lost }

// Release gives the lock up, which also closes Lost.
func (l *ServerLock) Release() {
	l.stop()
	<-l.lost
}

func (l *ServerLock) watch(ctx context.Context) {
	defer close(l.lost)
	defer func() {
		closing, cancel := context.WithTimeout(context.Background(), lockCheck)
		defer cancel()
		l.conn.Close(closing)
	}()
	for l.held(ctx) {
	}
}

// held waits for a while and reports whether the lock is still there. Waiting for a notification that nobody sends returns at once when the connection breaks.
func (l *ServerLock) held(ctx context.Context) bool {
	wait, cancel := context.WithTimeout(ctx, lockCheck)
	defer cancel()
	if _, err := l.conn.WaitForNotification(wait); err != nil && !pgconn.Timeout(err) {
		return false
	}
	query, cancelQuery := context.WithTimeout(ctx, lockCheck)
	defer cancelQuery()
	held := false
	err := l.conn.QueryRow(query, `
		select exists (
			select 1 from pg_locks l join pg_database d on d.oid = l.database
			where d.datname = current_database() and l.locktype = 'advisory' and l.granted
				and l.pid = pg_backend_pid() and l.classid = 0 and l.objid = $1 and l.objsubid = 1
		)`, serverLock).Scan(&held)
	return err == nil && held
}
