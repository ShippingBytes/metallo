package bmc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stmcginnis/gofish"
)

// capture records one request the mock BMC received, for shape assertions.
type capture struct {
	method string
	path   string
	body   map[string]any
}

// mockBMC is a hand-rolled minimal Redfish surface exposing exactly one
// ComputerSystem ("1") with a CD VirtualMedia slot, enough to exercise the
// action request shapes without a real BMC or sushy.
type mockBMC struct {
	mu       sync.Mutex
	captured []capture
	inserted bool
}

func (m *mockBMC) record(r *http.Request) {
	var body map[string]any
	if b, _ := io.ReadAll(r.Body); len(b) > 0 {
		_ = json.Unmarshal(b, &body)
	}
	m.mu.Lock()
	m.captured = append(m.captured, capture{method: r.Method, path: r.URL.Path, body: body})
	m.mu.Unlock()
}

func (m *mockBMC) last(method, path string) (capture, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.captured) - 1; i >= 0; i-- {
		if m.captured[i].method == method && m.captured[i].path == path {
			return m.captured[i], true
		}
	}
	return capture{}, false
}

func (m *mockBMC) handler() http.Handler {
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, v)
	}

	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/redfish/v1/" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, `{"@odata.id":"/redfish/v1/","@odata.type":"#ServiceRoot.v1_5_0.ServiceRoot",
			"RedfishVersion":"1.6.0","Id":"RootService",
			"Systems":{"@odata.id":"/redfish/v1/Systems"}}`)
	})

	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"@odata.id":"/redfish/v1/Systems","Members@odata.count":1,
			"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`)
	})

	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			m.record(r)
			w.WriteHeader(http.StatusOK)
			return
		}
		writeJSON(w, `{"@odata.id":"/redfish/v1/Systems/1","@odata.type":"#ComputerSystem.v1_5_0.ComputerSystem",
			"Id":"1","UUID":"aa11bb22-cc33-dd44-ee55-ff6677889900","PowerState":"Off",
			"Boot":{"BootSourceOverrideTarget":"None","BootSourceOverrideEnabled":"Disabled"},
			"VirtualMedia":{"@odata.id":"/redfish/v1/Systems/1/VirtualMedia"},
			"Actions":{"#ComputerSystem.Reset":{"target":"/redfish/v1/Systems/1/Actions/ComputerSystem.Reset"}}}`)
	})

	mux.HandleFunc("/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", func(w http.ResponseWriter, r *http.Request) {
		m.record(r)
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/redfish/v1/Systems/1/VirtualMedia", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"@odata.id":"/redfish/v1/Systems/1/VirtualMedia","Members@odata.count":1,
			"Members":[{"@odata.id":"/redfish/v1/Systems/1/VirtualMedia/Cd"}]}`)
	})

	mux.HandleFunc("/redfish/v1/Systems/1/VirtualMedia/Cd", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		ins := m.inserted
		m.mu.Unlock()
		writeJSON(w, `{"@odata.id":"/redfish/v1/Systems/1/VirtualMedia/Cd","Id":"Cd","Name":"Virtual CD",
			"MediaTypes":["CD","DVD"],"Inserted":`+boolStr(ins)+`,
			"Actions":{
				"#VirtualMedia.InsertMedia":{"target":"/redfish/v1/Systems/1/VirtualMedia/Cd/Actions/VirtualMedia.InsertMedia"},
				"#VirtualMedia.EjectMedia":{"target":"/redfish/v1/Systems/1/VirtualMedia/Cd/Actions/VirtualMedia.EjectMedia"}}}`)
	})

	mux.HandleFunc("/redfish/v1/Systems/1/VirtualMedia/Cd/Actions/VirtualMedia.InsertMedia", func(w http.ResponseWriter, r *http.Request) {
		m.record(r)
		m.mu.Lock()
		m.inserted = true
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/redfish/v1/Systems/1/VirtualMedia/Cd/Actions/VirtualMedia.EjectMedia", func(w http.ResponseWriter, r *http.Request) {
		m.record(r)
		m.mu.Lock()
		m.inserted = false
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// connectMock dials the mock with no credentials (no Redfish session), which
// is all the action methods need.
func connectMock(t *testing.T, srv *httptest.Server) *Connection {
	t.Helper()
	api, err := gofish.ConnectContext(context.Background(), gofish.ClientConfig{
		Endpoint:   srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("connect mock: %v", err)
	}
	t.Cleanup(api.Logout)
	return &Connection{api: api}
}

func TestSetBootOverrideRequestShape(t *testing.T) {
	m := &mockBMC{}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	if err := c.SetBootOverride(context.Background(), "1", BootCD, true); err != nil {
		t.Fatalf("SetBootOverride: %v", err)
	}

	got, ok := m.last(http.MethodPatch, "/redfish/v1/Systems/1")
	if !ok {
		t.Fatal("no PATCH to system captured")
	}
	boot, _ := got.body["Boot"].(map[string]any)
	if boot["BootSourceOverrideTarget"] != "Cd" {
		t.Errorf("target = %v, want Cd", boot["BootSourceOverrideTarget"])
	}
	if boot["BootSourceOverrideEnabled"] != "Once" {
		t.Errorf("enabled = %v, want Once", boot["BootSourceOverrideEnabled"])
	}
	// Mode must be omitted: PATCHing it makes sushy-libvirt rebuild (and
	// wipe) the domain's loader config — see SetBootOverride's doc comment.
	if mode, present := boot["BootSourceOverrideMode"]; present {
		t.Errorf("BootSourceOverrideMode present (%v), want omitted", mode)
	}
}

func TestSetBootOverridePersistentPXE(t *testing.T) {
	m := &mockBMC{}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	if err := c.SetBootOverride(context.Background(), "1", BootPXE, false); err != nil {
		t.Fatalf("SetBootOverride: %v", err)
	}
	got, _ := m.last(http.MethodPatch, "/redfish/v1/Systems/1")
	boot, _ := got.body["Boot"].(map[string]any)
	if boot["BootSourceOverrideTarget"] != "Pxe" {
		t.Errorf("target = %v, want Pxe", boot["BootSourceOverrideTarget"])
	}
	if boot["BootSourceOverrideEnabled"] != "Continuous" {
		t.Errorf("enabled = %v, want Continuous", boot["BootSourceOverrideEnabled"])
	}
}

func TestPowerOnRequestShape(t *testing.T) {
	m := &mockBMC{}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	if err := c.PowerOn(context.Background(), "1"); err != nil {
		t.Fatalf("PowerOn: %v", err)
	}
	got, ok := m.last(http.MethodPost, "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset")
	if !ok {
		t.Fatal("no Reset POST captured")
	}
	if got.body["ResetType"] != "On" {
		t.Errorf("ResetType = %v, want On", got.body["ResetType"])
	}
}

func TestPowerCycleWhenOffPowersOn(t *testing.T) {
	// The mock system reports PowerState Off, so PowerCycle must issue On.
	m := &mockBMC{}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	if err := c.PowerCycle(context.Background(), "1"); err != nil {
		t.Fatalf("PowerCycle: %v", err)
	}
	got, _ := m.last(http.MethodPost, "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset")
	if got.body["ResetType"] != "On" {
		t.Errorf("ResetType = %v, want On (off host)", got.body["ResetType"])
	}
}

func TestInsertVirtualMediaRequestShape(t *testing.T) {
	m := &mockBMC{}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	url := "http://10.0.2.2:9000/prospect.iso"
	if err := c.InsertVirtualMedia(context.Background(), "1", url); err != nil {
		t.Fatalf("InsertVirtualMedia: %v", err)
	}
	got, ok := m.last(http.MethodPost, "/redfish/v1/Systems/1/VirtualMedia/Cd/Actions/VirtualMedia.InsertMedia")
	if !ok {
		t.Fatal("no InsertMedia POST captured")
	}
	if got.body["Image"] != url {
		t.Errorf("Image = %v, want %s", got.body["Image"], url)
	}
	if got.body["Inserted"] != true {
		t.Errorf("Inserted = %v, want true", got.body["Inserted"])
	}
	if got.body["WriteProtected"] != true {
		t.Errorf("WriteProtected = %v, want true", got.body["WriteProtected"])
	}
}

func TestEjectVirtualMediaWhenInserted(t *testing.T) {
	m := &mockBMC{inserted: true}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	if err := c.EjectVirtualMedia(context.Background(), "1"); err != nil {
		t.Fatalf("EjectVirtualMedia: %v", err)
	}
	if _, ok := m.last(http.MethodPost, "/redfish/v1/Systems/1/VirtualMedia/Cd/Actions/VirtualMedia.EjectMedia"); !ok {
		t.Fatal("no EjectMedia POST captured")
	}
}

func TestFindSystemByUUID(t *testing.T) {
	m := &mockBMC{}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	// Match on SMBIOS UUID (case-insensitive), the manifest's system_uuid key.
	st, err := c.PowerState(context.Background(), "AA11BB22-CC33-DD44-EE55-FF6677889900")
	if err != nil {
		t.Fatalf("PowerState by uuid: %v", err)
	}
	if st != "Off" {
		t.Errorf("PowerState = %q, want Off", st)
	}
}

func TestUnknownSystem(t *testing.T) {
	m := &mockBMC{}
	srv := httptest.NewServer(m.handler())
	defer srv.Close()
	c := connectMock(t, srv)

	err := c.PowerOn(context.Background(), "does-not-exist")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want not-found error, got %v", err)
	}
}
