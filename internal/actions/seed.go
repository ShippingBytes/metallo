package actions

import (
	"archive/tar"
	"bytes"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/shippingbytes/metallo/internal/store"
)

// SeedHost is the template context exposed to a profile's seed_user_data
// under .Host: the host's identity and headline facts flattened to plain
// strings (templates should not deal in nil pointers). A profile template
// like
//
//	#cloud-config
//	hostname: node-{{.Host.Serial}}
//
// renders per host at provision time.
type SeedHost struct {
	ID       string
	Endpoint string
	SystemID string
	Vendor   string
	Model    string
	Serial   string
	CPUArch  string
	CPUModel string
	Labels   map[string]string
}

// seedContext is the root template context ({{.Host...}}).
type seedContext struct {
	Host SeedHost
}

func seedHostFrom(h store.Host) SeedHost {
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	labels := h.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	return SeedHost{
		ID:       h.ID.String(),
		Endpoint: h.Endpoint,
		SystemID: h.SystemID,
		Vendor:   deref(h.Vendor),
		Model:    deref(h.Model),
		Serial:   deref(h.Serial),
		CPUArch:  deref(h.CPUArch),
		CPUModel: deref(h.CPUModel),
		Labels:   labels,
	}
}

// RenderSeedUserData renders a profile's seed_user_data Go text/template
// against the host. missingkey=error so a typo'd field fails the action
// loudly instead of provisioning a host with silently-empty config.
func RenderSeedUserData(tmpl string, h store.Host) (string, error) {
	t, err := template.New("seed").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "", fmt.Errorf("parsing seed_user_data template: %w", err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, seedContext{Host: seedHostFrom(h)}); err != nil {
		return "", fmt.Errorf("rendering seed_user_data template: %w", err)
	}
	return buf.String(), nil
}

// PackageSeedTar builds the NoCloud seed tar the provisioning contract
// expects (docs/notes/provisioning-contract.md): `user-data` and `meta-data`
// regular files at the archive root. meta-data carries a stable instance-id
// derived from the host id so cloud-init treats a reprovision as a fresh
// instance boot per profile write.
func PackageSeedTar(userData string, h store.Host) ([]byte, error) {
	metaData := fmt.Sprintf("instance-id: metallo-%s\n", h.ID)

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now()
	for _, f := range []struct {
		name, body string
	}{
		{"user-data", userData},
		{"meta-data", metaData},
	} {
		if err := tw.WriteHeader(&tar.Header{
			Name:    f.name,
			Mode:    0o644,
			Size:    int64(len(f.body)),
			ModTime: now,
		}); err != nil {
			return nil, fmt.Errorf("writing %s tar header: %w", f.name, err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			return nil, fmt.Errorf("writing %s: %w", f.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("closing seed tar: %w", err)
	}
	return buf.Bytes(), nil
}

// ValidateSeedTemplate is the write-time check the API applies to a
// profile's seed_user_data: the template must parse. Execution errors
// (missing keys) can only surface per host at provision time.
func ValidateSeedTemplate(tmpl string) error {
	if strings.TrimSpace(tmpl) == "" {
		return nil
	}
	_, err := template.New("seed").Option("missingkey=error").Parse(tmpl)
	return err
}
