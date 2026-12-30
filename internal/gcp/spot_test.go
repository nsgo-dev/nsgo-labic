package gcp

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestCreateSpotInstance(t *testing.T) {
	var body map[string]any
	client, credentials := fakeCompute(t, func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{"name":"operation-1"}`))
	})
	spec := Spec{Project: "p", Zone: "us-central1-a", MachineType: "n2-standard-8", Image: "projects/images/global/images/family/ci", Name: "labic-job-1", MaxRunSeconds: 900}
	create := func() map[string]any {
		t.Helper()
		if _, err := client.CreateInstance(context.Background(), credentials, spec); err != nil {
			t.Fatal(err)
		}
		schedule, _ := body["scheduling"].(map[string]any)
		return schedule
	}
	schedule := create()
	if schedule["instanceTerminationAction"] != "DELETE" || schedule["provisioningModel"] != nil || body["advancedMachineFeatures"] != nil || body["displayDevice"] != nil {
		t.Fatalf("plain machine = %+v", body)
	}
	// Without a service account, nothing on the machine can get a token.
	if body["serviceAccounts"] != nil {
		t.Fatalf("the machine got a service account: %+v", body["serviceAccounts"])
	}
	spec.Spot, spec.NestedVirtualization, spec.Display = true, true, true
	schedule = create()
	if schedule["provisioningModel"] != "SPOT" || schedule["onHostMaintenance"] != "TERMINATE" || schedule["automaticRestart"] != false || schedule["instanceTerminationAction"] != "DELETE" || schedule["maxRunDuration"].(map[string]any)["seconds"] != "900" {
		t.Fatalf("spot schedule = %+v", schedule)
	}
	if features, _ := body["advancedMachineFeatures"].(map[string]any); features["enableNestedVirtualization"] != true {
		t.Fatalf("features = %+v", body["advancedMachineFeatures"])
	}
	if display, _ := body["displayDevice"].(map[string]any); display["enableDisplay"] != true {
		t.Fatalf("display = %+v", body["displayDevice"])
	}
}

func TestPublicAddress(t *testing.T) {
	var body struct {
		NetworkInterfaces []map[string]any `json:"networkInterfaces"`
	}
	client, credentials := fakeCompute(t, func(w http.ResponseWriter, r *http.Request) {
		body.NetworkInterfaces = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{"name":"operation-1"}`))
	})
	want := map[string]any{"network": "global/networks/runners", "subnetwork": "regions/us-central1/subnetworks/runners"}
	spec := Spec{Project: "p", Zone: "us-central1-a", MachineType: "n2-standard-8", Image: "projects/images/global/images/ci", Name: "labic-job-1", Network: "runners", Subnet: "runners"}
	for _, public := range []bool{false, true} {
		if spec.PublicAddress = public; public {
			// Without natIP the address is ephemeral. It goes with the machine.
			want["accessConfigs"] = []any{map[string]any{"name": "External NAT", "type": "ONE_TO_ONE_NAT"}}
		}
		if _, err := client.CreateInstance(context.Background(), credentials, spec); err != nil {
			t.Fatal(err)
		}
		if len(body.NetworkInterfaces) != 1 || !reflect.DeepEqual(body.NetworkInterfaces[0], want) {
			t.Errorf("public address %v: network interfaces = %+v", public, body.NetworkInterfaces)
		}
	}
}

func TestPreempted(t *testing.T) {
	answer, filter := `{}`, ""
	client, credentials := fakeCompute(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/projects/p/zones/z/operations") {
			t.Errorf("path = %s", r.URL.Path)
		}
		filter = r.URL.Query().Get("filter")
		w.Write([]byte(answer))
	})
	if preempted, err := client.Preempted(context.Background(), credentials, "p", "z", "labic-job-1"); err != nil || preempted {
		t.Fatalf("without operations = %v, %v", preempted, err)
	}
	if filter != `targetLink eq ".*/instances/labic-job-1"` {
		t.Fatalf("filter = %s", filter)
	}
	answer = `{"items":[{"operationType":"insert"},{"operationType":"compute.instances.preempted"}]}`
	if preempted, err := client.Preempted(context.Background(), credentials, "p", "z", "labic-job-1"); err != nil || !preempted {
		t.Fatalf("preempted = %v, %v", preempted, err)
	}
}
