package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestMain lets the tests start this program as separate processes.
func TestMain(m *testing.M) {
	if os.Getenv("LABIC_TEST_SERVER") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// newDatabase creates an empty database and returns its address and a connection to it.
func newDatabase(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	dsn := os.Getenv("LABIC_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LABIC_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := "labic_process_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(ctx, "create database "+name); err != nil {
		t.Fatal(err)
	}
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	address.Path = "/" + name
	conn, err := pgx.Connect(ctx, address.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close(ctx)
		if _, err := admin.Exec(ctx, "drop database "+name+" with (force)"); err != nil {
			t.Error(err)
		}
		admin.Close(ctx)
	})
	return address.String(), conn
}

// process is this program with its own log.
type process struct {
	cmd  *exec.Cmd
	url  string
	done chan struct{}
	mu   sync.Mutex
	log  bytes.Buffer
}

func (p *process) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.log.Write(data)
}

func (p *process) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.log.String()
}

func (p *process) healthy() bool {
	client := http.Client{Timeout: time.Second}
	resp, err := client.Get(p.url + "/healthz")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (p *process) ended() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func eventually(t *testing.T, what string, p *process, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("not in time: %s\n%s", what, p.output())
}

func start(t *testing.T, dsn, keyFile string, args ...string) *process {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	p := &process{cmd: exec.Command(os.Args[0], args...), url: "http://" + address, done: make(chan struct{})}
	p.cmd.Env = []string{
		"USER=" + os.Getenv("USER"), "HOME=" + os.Getenv("HOME"), "LABIC_TEST_SERVER=1", "LABIC_DATABASE_URL=" + dsn, "LABIC_LISTEN=" + address,
		"LABIC_SECRET_KEY=" + strings.Repeat("k", 32), "LABIC_GITHUB_APP_ID=1", "LABIC_GITHUB_PRIVATE_KEY_FILE=" + keyFile,
		"LABIC_GITHUB_CLIENT_ID=id", "LABIC_GITHUB_CLIENT_SECRET=secret", "LABIC_GITHUB_APP_SLUG=app",
	}
	p.cmd.Stdout, p.cmd.Stderr = p, p
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		<-p.done
	})
	return p
}

func writeKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "app.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPostgresOneControlPlane(t *testing.T) {
	dsn, conn := newDatabase(t)
	key := writeKey(t)
	first := start(t, dsn, key)
	eventually(t, "the first process serves", first, first.healthy)
	second := start(t, dsn, key)
	eventually(t, "the second process waits", second, func() bool {
		return strings.Contains(second.output(), "waiting for another control plane to stop")
	})
	time.Sleep(2 * time.Second)
	if second.healthy() || second.ended() || !first.healthy() {
		t.Fatalf("two control planes:\n%s\n%s", first.output(), second.output())
	}
	migrate := start(t, dsn, key, "migrate")
	eventually(t, "migrate ends", migrate, migrate.ended)
	if migrate.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(migrate.output(), "another control plane uses this database") {
		t.Fatalf("migrate beside a control plane:\n%s", migrate.output())
	}

	if _, err := conn.Exec(t.Context(), `
		select pg_terminate_backend(l.pid) from pg_locks l join pg_database d on d.oid = l.database
		where d.datname = current_database() and l.locktype = 'advisory' and l.objid = 727002`); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first process ends", first, first.ended)
	if first.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(first.output(), "lost the database lock") {
		t.Fatalf("the first process:\n%s", first.output())
	}
	eventually(t, "the second process takes over", second, second.healthy)
	if err := second.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second process stops", second, second.ended)
	if code := second.cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("exit code %d:\n%s", code, second.output())
	}
}

func TestPostgresCommandsNeverMigrate(t *testing.T) {
	dsn, conn := newDatabase(t)
	key := writeKey(t)
	run := func(args ...string) (int, string) {
		t.Helper()
		p := start(t, dsn, key, args...)
		eventually(t, strings.Join(args, " "), p, p.ended)
		return p.cmd.ProcessState.ExitCode(), p.output()
	}
	refused := func(want string, args ...string) {
		t.Helper()
		if code, out := run(args...); code != 1 || !strings.Contains(out, want) {
			t.Fatalf("%v ended with %d:\n%s", args, code, out)
		}
	}
	refused("schema is older", "platform-agents")
	if code, out := run("migrate", "--plan"); code != 0 || !strings.Contains(out, "001_init.sql") {
		t.Fatalf("plan ended with %d:\n%s", code, out)
	}
	tables := 0
	if err := conn.QueryRow(t.Context(), `select count(*) from information_schema.tables where table_schema = 'public'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("commands made %d tables, %v", tables, err)
	}

	if code, out := run("migrate"); code != 0 || strings.Contains(out, "\n0 migrations applied") {
		t.Fatalf("migrate ended with %d:\n%s", code, out)
	}
	if code, out := run("platform-agents"); code != 0 {
		t.Fatalf("a command on the current schema ended with %d:\n%s", code, out)
	}
	if _, err := conn.Exec(t.Context(), `delete from schema_migrations where version like '001%'`); err != nil {
		t.Fatal(err)
	}
	refused("1 migrations pending", "platform-agents")
	if _, err := conn.Exec(t.Context(), `insert into schema_migrations (version) values ('001_init.sql'), ('999_future.sql')`); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"platform-agents"}, {"migrate"}, {}} {
		refused("schema is newer than this program (999_future.sql)", args...)
	}
}

func TestPostgresPauseCommands(t *testing.T) {
	dsn, conn := newDatabase(t)
	key := writeKey(t)
	run := func(wantCode int, want string, args ...string) {
		t.Helper()
		p := start(t, dsn, key, args...)
		eventually(t, strings.Join(args, " "), p, p.ended)
		if code := p.cmd.ProcessState.ExitCode(); code != wantCode || !strings.Contains(p.output(), want) {
			t.Fatalf("%v ended with %d:\n%s", args, code, p.output())
		}
	}
	reason := func(want string) {
		t.Helper()
		got := ""
		if err := conn.QueryRow(t.Context(), `select reason from build_pause`).Scan(&got); err != nil || got != want {
			t.Fatalf("reason = %q, %v", got, err)
		}
	}
	run(0, "migrations applied", "migrate")
	run(1, "builds are not paused", "resume")
	run(1, "--reason is required", "pause")
	run(0, "builds are paused", "pause", "--reason", "We are repairing the network.")
	reason("We are repairing the network.")
	run(0, "queued builds start", "resume")
	reason("")
	run(1, "builds are not paused", "resume")
}
