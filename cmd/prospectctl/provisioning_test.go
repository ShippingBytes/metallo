package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testProfile() Profile {
	return Profile{
		ID:          uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"),
		Name:        "ubuntu-server",
		ImageURL:    "https://boot.example/img.zst",
		ImageSHA256: strings.Repeat("a", 64),
		Description: "Ubuntu 24.04 server",
		CreatedAt:   time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		UpdatedAt:   time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}
}

func TestRunProfilesListTable(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/profiles" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Profile{testProfile()})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runProfilesList([]string{"--server", ts.URL}, &stdout, &stderr); err != nil {
		t.Fatalf("runProfilesList: %v (stderr: %s)", err, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"aaaaaaaa", "ubuntu-server", "https://boot.example/img.zst", "1 profile(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunProfilesCreateSendsRequestBody(t *testing.T) {
	var gotReq createProfileRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(testProfile())
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runProfilesCreate([]string{
		"--server", ts.URL,
		"--name", "ubuntu-server",
		"--image-url", "https://boot.example/img.zst",
		"--image-sha256", strings.Repeat("a", 64),
		"--description", "Ubuntu 24.04 server",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("runProfilesCreate: %v (stderr: %s)", err, stderr.String())
	}
	if gotReq.Name != "ubuntu-server" || gotReq.ImageURL != "https://boot.example/img.zst" || gotReq.ImageSHA256 != strings.Repeat("a", 64) {
		t.Errorf("server received %+v", gotReq)
	}
	if !strings.Contains(stdout.String(), "ubuntu-server") {
		t.Errorf("expected profile name in output, got:\n%s", stdout.String())
	}
}

func TestRunProfilesCreateRequiresCoreFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runProfilesCreate([]string{"--server", "http://unused"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error, got nil")
	}
	if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}

func TestRunProfilesCreateSeedUserDataFile(t *testing.T) {
	tmp := t.TempDir() + "/seed.yaml"
	seed := "#cloud-config\npackages: [vim]\n"
	if err := writeFile(tmp, seed); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	var gotReq createProfileRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(testProfile())
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runProfilesCreate([]string{
		"--server", ts.URL,
		"--name", "ubuntu-server",
		"--image-url", "https://boot.example/img.zst",
		"--image-sha256", strings.Repeat("a", 64),
		"--seed-user-data-file", tmp,
	}, &stdout, &stderr); err != nil {
		t.Fatalf("runProfilesCreate: %v (stderr: %s)", err, stderr.String())
	}
	if gotReq.SeedUserData != seed {
		t.Errorf("seed_user_data = %q, want %q", gotReq.SeedUserData, seed)
	}
}

func TestRunProfilesCreateRejectsBothSeedFlags(t *testing.T) {
	tmp := t.TempDir() + "/seed.yaml"
	if err := writeFile(tmp, "#cloud-config\n"); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	var stdout, stderr bytes.Buffer
	err := runProfilesCreate([]string{
		"--server", "http://unused",
		"--name", "x", "--image-url", "x", "--image-sha256", strings.Repeat("a", 64),
		"--seed-user-data", "inline",
		"--seed-user-data-file", tmp,
	}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error, got nil")
	}
	if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}

func testRule() Rule {
	return Rule{
		ID:        uuid.MustParse("bbbbbbbb-cccc-dddd-eeee-ffffffffffff"),
		Name:      "x86-to-ubuntu",
		Priority:  10,
		Selector:  `cpu_arch == "x86_64"`,
		ProfileID: uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"),
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
	}
}

func TestRunRulesListTable(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Rule{testRule()})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runRulesList([]string{"--server", ts.URL}, &stdout, &stderr); err != nil {
		t.Fatalf("runRulesList: %v (stderr: %s)", err, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"bbbbbbbb", "x86-to-ubuntu", "10", `cpu_arch == "x86_64"`, "1 rule(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunRulesCreateSendsRequestBody(t *testing.T) {
	pid := uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee").String()
	var gotReq createRuleRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/rules" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(testRule())
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runRulesCreate([]string{
		"--server", ts.URL,
		"--name", "x86-to-ubuntu",
		"--priority", "10",
		"--selector", `cpu_arch == "x86_64"`,
		"--profile-id", pid,
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("runRulesCreate: %v (stderr: %s)", err, stderr.String())
	}
	if gotReq.Name != "x86-to-ubuntu" || gotReq.Priority != 10 || gotReq.ProfileID != pid {
		t.Errorf("server received %+v", gotReq)
	}
}

func TestRunRulesCreateRequiresCoreFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runRulesCreate([]string{"--server", "http://unused", "--name", "x"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error, got nil")
	}
	if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}

func TestRunRulesDryRunPostAndRender(t *testing.T) {
	hostID := uuid.MustParse("11111111-2222-3333-4444-555555555555").String()
	res := DryRunResult{
		Counts: map[string]int{"assign": 1, "change": 0, "clear": 0, "ambiguous": 0},
		WouldAssign: []DryRunHost{{
			HostID:     hostID,
			NewProfile: uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee").String(),
			Rule:       "x86-to-ubuntu",
		}},
		Skipped: 2,
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/rules/dry-run" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runRulesDryRun([]string{"--server", ts.URL}, &stdout, &stderr); err != nil {
		t.Fatalf("runRulesDryRun: %v (stderr: %s)", err, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"assign", "1", "WOULD ASSIGN", "11111111", "x86-to-ubuntu", "skipped (no facts)", "2"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunRulesDryRunJSON(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(DryRunResult{Counts: map[string]int{"assign": 0}})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runRulesDryRun([]string{"--server", ts.URL, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("runRulesDryRun: %v (stderr: %s)", err, stderr.String())
	}
	var got DryRunResult
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decoding JSON output: %v\noutput: %s", err, stdout.String())
	}
	if got.Counts["assign"] != 0 {
		t.Errorf("counts = %v, want assign=0", got.Counts)
	}
}

func testAction() Action {
	return Action{
		ID:        uuid.MustParse("cccccccc-dddd-eeee-ffff-aaaaaaaaaaaa"),
		HostID:    uuid.MustParse("11111111-2222-3333-4444-555555555555"),
		Type:      "inspect",
		Status:    "succeeded",
		CreatedBy: "alice",
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Steps: []ActionStep{{
			At:   time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC),
			Step: "collect-facts",
		}},
	}
}

func TestRunActionsListTable(t *testing.T) {
	var gotLimit string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/actions", func(w http.ResponseWriter, r *http.Request) {
		gotLimit = r.URL.Query().Get("limit")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Action{testAction()})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runActionsList([]string{"--server", ts.URL, "--limit", "5"}, &stdout, &stderr); err != nil {
		t.Fatalf("runActionsList: %v (stderr: %s)", err, stderr.String())
	}
	if gotLimit != "5" {
		t.Errorf("server saw limit=%q, want 5", gotLimit)
	}
	out := stdout.String()
	for _, want := range []string{"cccccccc", "inspect", "succeeded", "alice", "1 action(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunActionsListByHost(t *testing.T) {
	hostID := "11111111-2222-3333-4444-555555555555"
	var hitPath string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/actions", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("actions list should not call the unfiltered endpoint when --host is set")
	})
	mux.HandleFunc("/api/v1/hosts/"+hostID+"/actions", func(w http.ResponseWriter, r *http.Request) {
		hitPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Action{testAction()})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runActionsList([]string{"--server", ts.URL, "--host", hostID}, &stdout, &stderr); err != nil {
		t.Fatalf("runActionsList: %v (stderr: %s)", err, stderr.String())
	}
	if hitPath != "/api/v1/hosts/"+hostID+"/actions" {
		t.Errorf("expected host-scoped path, got %q", hitPath)
	}
}

func TestRunActionsGetDetail(t *testing.T) {
	a := testAction()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a)
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runActionsGet([]string{"--server", ts.URL, a.ID.String()}, &stdout, &stderr); err != nil {
		t.Fatalf("runActionsGet: %v (stderr: %s)", err, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{a.ID.String(), a.HostID.String(), "inspect", "succeeded", "collect-facts"} {
		if !strings.Contains(out, want) {
			t.Errorf("detail output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunActionsGetRequiresExactlyOneArg(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runActionsGet([]string{"--server", "http://unused"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error, got nil")
	}
	if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}

// TestRunDispatchProfilesRulesActions asserts the top-level dispatch wires
// the new subcommands through run() (not just the per-command runners).
func TestRunDispatchProfilesRulesActions(t *testing.T) {
	cases := []struct {
		cmd string
		h   func(http.ResponseWriter, *http.Request)
	}{
		{"profiles", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode([]Profile{})
		}},
		{"rules", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode([]Rule{})
		}},
		{"actions", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode([]Action{})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.cmd, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(tc.h))
			defer ts.Close()
			var stdout, stderr bytes.Buffer
			code := run([]string{tc.cmd, "list", "--server", ts.URL, "--json"}, &stdout, &stderr)
			if code != exitOK {
				t.Errorf("dispatch %s list: exit code = %d, want %d (stderr: %s)", tc.cmd, code, exitOK, stderr.String())
			}
		})
	}
}

// writeFile is a tiny test helper that writes content to path.
func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}
