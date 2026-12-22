package launcher

import (
	"context"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
)

type recordingGCP struct {
	gcp.Client
	spec    gcp.Spec
	deleted string
}

func (r *recordingGCP) CreateInstance(_ context.Context, _ []byte, spec gcp.Spec) (string, error) {
	r.spec = spec
	return spec.Name, nil
}

func (r *recordingGCP) DeleteInstance(_ context.Context, _ []byte, project, zone, name string) error {
	r.deleted = project + "/" + zone + "/" + name
	return nil
}

func TestGCPLaunch(t *testing.T) {
	client := &recordingGCP{}
	l := GCP{Client: client, Project: "p", Zone: "z", MachineType: "e2-standard-4", Image: "projects/p/global/images/i"}
	req := Request{RunnerID: "labic-build-1-aa", URL: "https://labic.test", LaunchToken: "tok", MaxMinutes: 30}
	if err := l.Launch(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if client.spec.Name != req.RunnerID || client.spec.MaxRunSeconds != 45*60 {
		t.Fatalf("spec = %+v", client.spec)
	}
	script := client.spec.Metadata["startup-script"]
	if !strings.Contains(script, "LABIC_LAUNCH_TOKEN='tok'") || !strings.Contains(script, "runuser -u builder") {
		t.Fatalf("script = %s", script)
	}
	if err := l.Destroy(context.Background(), req.RunnerID); err != nil || client.deleted != "p/z/labic-build-1-aa" {
		t.Fatalf("deleted = %q, %v", client.deleted, err)
	}
	req.URL = "https://x' ; id '"
	if err := l.Launch(context.Background(), req); err == nil {
		t.Fatal("a quote in the URL was accepted")
	}
}
