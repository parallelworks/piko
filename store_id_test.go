package code

import (
	"os"
	"sync"
	"testing"

	"github.com/parallelworks/core/cmd/cli/cmd/code/appdirs"
	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	"github.com/parallelworks/core/cmd/cli/cmd/code/tunnel"
)

func TestStoreIdIsSharedByDaemonsStartingAtOnce(t *testing.T) {
	setTestHome(t)
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			id, err := loadStoreId()
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	wg.Wait()
	if !tunnel.AgentdMachineIDPattern.MatchString(ids[0]) {
		t.Fatalf("store id %q does not match the wire pattern", ids[0])
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("racing daemons minted different store ids: %q", ids)
		}
	}
}

func TestGarbledStoreIdIsNotReplaced(t *testing.T) {
	setTestHome(t)
	path, err := storeIdPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := appdirs.EnsureParent(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not-an-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, err := loadStoreId(); err != nil || id != "" {
		t.Fatalf("garbled store id: got %q, %v; want none", id, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "not-an-id\n" {
		t.Fatalf("garbled store id file was rewritten: %q, %v", data, err)
	}
}

func TestStatusReportsStoreId(t *testing.T) {
	s, srv := newTestServer(t)
	status := getJSON[serverapi.Status](t, srv.URL+"/v1/status")
	if status.StoreId == "" || status.StoreId != s.storeId() {
		t.Fatalf("status storeId %q, want %q", status.StoreId, s.storeId())
	}
}
