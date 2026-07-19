package main

import (
	"reflect"
	"testing"
)

func TestScalarValue(t *testing.T) {
	md := []byte("instance-id: iid-1\nlocal-hostname: prospect-e2e-host\n")
	if got := scalarValue(md, "local-hostname"); got != "prospect-e2e-host" {
		t.Errorf("local-hostname = %q", got)
	}
	ud := []byte("#cloud-config\nhostname: \"quoted-host\"\nruncmd:\n  - curl x\n")
	if got := scalarValue(ud, "hostname"); got != "quoted-host" {
		t.Errorf("hostname = %q", got)
	}
	if got := scalarValue(ud, "absent"); got != "" {
		t.Errorf("absent key = %q, want empty", got)
	}
}

func TestHostnameFromPrefersMetaData(t *testing.T) {
	s := seed{
		userData: []byte("#cloud-config\nhostname: from-user\n"),
		metaData: []byte("local-hostname: from-meta\n"),
	}
	if got := hostnameFrom(s); got != "from-meta" {
		t.Errorf("hostnameFrom = %q, want from-meta", got)
	}
	s.metaData = nil
	if got := hostnameFrom(s); got != "from-user" {
		t.Errorf("hostnameFrom without meta = %q, want from-user", got)
	}
}

func TestRuncmdURLs(t *testing.T) {
	ud := []byte(`#cloud-config
hostname: h
runcmd:
  - curl -sf "http://10.0.2.2:9099/marker?host=h"
  - ["curl", "-sf", "http://10.0.2.2:9099/second"]
  - echo not-a-curl http://ignored.example/x
write_files:
  - path: /tmp/x
`)
	want := []string{
		"http://10.0.2.2:9099/marker?host=h",
		"http://10.0.2.2:9099/second",
	}
	if got := runcmdURLs(ud); !reflect.DeepEqual(got, want) {
		t.Errorf("runcmdURLs = %v, want %v", got, want)
	}
}

func TestRuncmdURLsStopsAtNextKey(t *testing.T) {
	ud := []byte("runcmd:\n  - curl http://a/1\nfinal_message: done\n  - curl http://a/2\n")
	if got := runcmdURLs(ud); !reflect.DeepEqual(got, []string{"http://a/1"}) {
		t.Errorf("runcmdURLs = %v, want just http://a/1", got)
	}
}
