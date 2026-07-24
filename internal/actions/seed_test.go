package actions

import (
	"archive/tar"
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

func testHost() store.Host {
	serial := "SN-1234"
	vendor := "QEMU"
	arch := "amd64"
	return store.Host{
		ID:       uuid.MustParse("6b1e7a10-0000-0000-0000-000000000001"),
		Endpoint: "http://127.0.0.1:8000",
		SystemID: "sys-1",
		Serial:   &serial,
		Vendor:   &vendor,
		CPUArch:  &arch,
		Labels:   map[string]string{"vendor": "qemu", "team": "ml"},
	}
}

func TestRenderSeedUserData(t *testing.T) {
	tmpl := "#cloud-config\nhostname: node-{{.Host.Serial}}\n# vendor={{.Host.Labels.vendor}} arch={{.Host.CPUArch}}\n"
	got, err := RenderSeedUserData(tmpl, testHost())
	if err != nil {
		t.Fatalf("RenderSeedUserData: %v", err)
	}
	for _, want := range []string{"hostname: node-SN-1234", "vendor=qemu", "arch=amd64"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered seed missing %q:\n%s", want, got)
		}
	}
}

func TestRenderSeedUserDataMissingFieldFails(t *testing.T) {
	if _, err := RenderSeedUserData("{{.Host.DoesNotExist}}", testHost()); err == nil {
		t.Fatal("expected an error for an unknown field, got nil")
	}
}

func TestValidateSeedTemplate(t *testing.T) {
	if err := ValidateSeedTemplate(""); err != nil {
		t.Errorf("empty template should validate, got %v", err)
	}
	if err := ValidateSeedTemplate("hostname: {{.Host.Serial}}"); err != nil {
		t.Errorf("good template should validate, got %v", err)
	}
	if err := ValidateSeedTemplate("{{.Host.Serial"); err == nil {
		t.Error("unclosed action should fail validation")
	}
}

func TestPackageSeedTar(t *testing.T) {
	h := testHost()
	b, err := PackageSeedTar("#cloud-config\nhostname: x\n", h)
	if err != nil {
		t.Fatalf("PackageSeedTar: %v", err)
	}

	// The contract requires user-data and meta-data as regular files at the
	// archive root (docs/notes/provisioning-contract.md).
	tr := tar.NewReader(bytes.NewReader(b))
	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("reading tar: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			t.Errorf("%s: not a regular file (%v)", hdr.Name, hdr.Typeflag)
		}
		body, _ := io.ReadAll(tr)
		files[hdr.Name] = string(body)
	}
	if !strings.Contains(files["user-data"], "hostname: x") {
		t.Errorf("user-data = %q", files["user-data"])
	}
	if !strings.Contains(files["meta-data"], "instance-id: metallo-"+h.ID.String()) {
		t.Errorf("meta-data = %q", files["meta-data"])
	}
	if len(files) != 2 {
		t.Errorf("tar carries %d files, want exactly user-data + meta-data: %v", len(files), files)
	}
}
