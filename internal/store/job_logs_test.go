package store

import (
	"context"
	"testing"
	"time"
)

func TestMemoryJobLogs(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	now := time.Now()
	lines := []string{"first", "second"}
	if n, err := st.AppendJobLogs(ctx, 10, 1, "labic-1-1", "Runner_01.log", 0, lines, now); err != nil || n != 2 {
		t.Fatalf("append = %d err = %v", n, err)
	}
	if n, err := st.AppendJobLogs(ctx, 10, 1, "labic-1-1", "Runner_01.log", 0, lines, now); err != nil || n != 0 {
		t.Fatalf("duplicate append = %d err = %v", n, err)
	}
	if n, err := st.AppendJobLogs(ctx, 10, 1, "labic-1-1", "Runner_01.log", 12, []string{"third"}, now); err != nil || n != 1 {
		t.Fatalf("second append = %d err = %v", n, err)
	}
	tail, err := st.JobLogTail(ctx, 10, 2)
	if err != nil || len(tail) != 2 || tail[0].Text != "second" || tail[1].Text != "third" {
		t.Fatalf("tail = %+v err = %v", tail, err)
	}
	after, err := st.JobLogsAfter(ctx, 10, tail[0].ID, 10)
	if err != nil || len(after) != 1 || after[0].Text != "third" {
		t.Fatalf("after = %+v err = %v", after, err)
	}
	if err := st.TrimJobLogs(ctx, 10, 2); err != nil {
		t.Fatal(err)
	}
	tail, _ = st.JobLogTail(ctx, 10, 10)
	if len(tail) != 2 || tail[0].Text != "second" {
		t.Fatalf("trimmed = %+v", tail)
	}
	if removed, err := st.PruneJobLogs(ctx, now.Add(time.Hour)); err != nil || removed != 2 {
		t.Fatalf("prune = %d err = %v", removed, err)
	}
}
