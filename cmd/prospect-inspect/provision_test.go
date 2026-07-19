package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveURL(t *testing.T) {
	tests := []struct {
		name, v, server, want string
	}{
		{"empty", "", "http://10.0.2.2:80", ""},
		{"absolute http", "http://10.0.2.2:9/img.zst", "http://x", "http://10.0.2.2:9/img.zst"},
		{"absolute https", "https://reg/img.zst", "http://x", "https://reg/img.zst"},
		{"path against server", "/provision-status", "http://10.0.2.2:9099", "http://10.0.2.2:9099/provision-status"},
		{"path no leading slash", "seed.tar", "http://10.0.2.2:9099/", "http://10.0.2.2:9099/seed.tar"},
		{"path without server", "/x", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveURL(tt.v, tt.server); got != tt.want {
				t.Errorf("resolveURL(%q, %q) = %q, want %q", tt.v, tt.server, got, tt.want)
			}
		})
	}
}

func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFetchSeedTar(t *testing.T) {
	discard := func(string, ...any) {}

	t.Run("valid seed with dot-prefixed paths", func(t *testing.T) {
		body := tarball(t, map[string]string{
			"./user-data": "#cloud-config\nhostname: h\n",
			"./meta-data": "instance-id: iid-1\n",
			"extra/junk":  "flattened by base name",
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body)
		}))
		defer srv.Close()

		files, err := fetchSeedTar(context.Background(), srv.URL, discard)
		if err != nil {
			t.Fatalf("fetchSeedTar: %v", err)
		}
		if string(files["user-data"]) != "#cloud-config\nhostname: h\n" {
			t.Errorf("user-data content = %q", files["user-data"])
		}
		if _, ok := files["meta-data"]; !ok {
			t.Error("meta-data missing")
		}
		if _, ok := files["junk"]; !ok {
			t.Error("nested file should be flattened to base name")
		}
	})

	t.Run("missing meta-data rejected", func(t *testing.T) {
		body := tarball(t, map[string]string{"user-data": "#cloud-config\n"})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body)
		}))
		defer srv.Close()
		if _, err := fetchSeedTar(context.Background(), srv.URL, discard); err == nil {
			t.Fatal("want error for seed tar without meta-data")
		}
	})
}

func TestStatusReportShape(t *testing.T) {
	// The JSON shape is contract (docs/notes/provisioning-contract.md):
	// assert key presence/omission rather than round-tripping.
	rep := StatusReport{
		SchemaVersion: StatusReportVersion,
		SystemUUID:    "abc",
		Phase:         phaseStep,
		Step:          "write-image",
		TargetDisk:    "/dev/sda",
		BytesWritten:  42,
		Timestamp:     "2026-07-19T00:00:00Z",
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"schema_version", "system_uuid", "phase", "step", "target_disk", "bytes_written", "timestamp"} {
		if _, ok := m[want]; !ok {
			t.Errorf("marshalled report missing %q: %s", want, b)
		}
	}
	for _, absent := range []string{"error", "message", "image_sha256"} {
		if _, ok := m[absent]; ok {
			t.Errorf("empty field %q should be omitted: %s", absent, b)
		}
	}
}

func TestReporterSendsTokenAndSequence(t *testing.T) {
	var got []StatusReport
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokens = append(tokens, r.Header.Get("X-Prospect-Token"))
		var rep StatusReport
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			t.Errorf("bad report body: %v", err)
		}
		got = append(got, rep)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	discard := func(string, ...any) {}
	rep := newReporter(srv.URL, "tok123", "uuid-1", discard)
	rep.post(phaseStart, "", "starting", "")
	rep.targetDisk = "/dev/sda"
	rep.post(phaseStep, "select-disk", "picked", "")
	rep.post(phaseFailure, "write-image", "boom", "disk on fire")

	if len(got) != 3 {
		t.Fatalf("want 3 reports, got %d", len(got))
	}
	if got[0].Phase != phaseStart || got[1].Phase != phaseStep || got[2].Phase != phaseFailure {
		t.Errorf("phase sequence wrong: %+v", got)
	}
	if got[1].TargetDisk != "/dev/sda" {
		t.Errorf("step report should carry target_disk, got %+v", got[1])
	}
	if got[2].Error != "disk on fire" {
		t.Errorf("failure report should carry error, got %+v", got[2])
	}
	for i, tok := range tokens {
		if tok != "tok123" {
			t.Errorf("report %d missing X-Prospect-Token, got %q", i, tok)
		}
	}
}
