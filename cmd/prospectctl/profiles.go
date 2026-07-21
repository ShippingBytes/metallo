package main

import (
	"context"
	"flag"
	"io"
	"os"
	"time"
)

// runProfiles dispatches `prospectctl profiles <subcommand>`.
func runProfiles(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fprintf(stderr, "Usage: prospectctl profiles <list|create> [args]\n")
		return newUsageError("profiles: subcommand required (list|create)")
	}
	switch args[0] {
	case "list":
		return runProfilesList(args[1:], stdout, stderr)
	case "create":
		return runProfilesCreate(args[1:], stdout, stderr)
	default:
		return newUsageError("profiles: unknown subcommand %q (want list|create)", args[0])
	}
}

func runProfilesList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("profiles list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit full profile records as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl profiles list [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("profiles list: unexpected argument %q", fs.Arg(0))
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	profiles, err := newClient(*server).ListProfiles(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, profiles)
	}
	writeProfilesTable(stdout, profiles)
	return nil
}

func writeProfilesTable(w io.Writer, profiles []Profile) {
	tw := newTabwriter(w)
	fprintln(tw, "ID\tNAME\tIMAGE URL\tSHA256\tDESCRIPTION\tUPDATED")
	for _, p := range profiles {
		fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			shortID(p.ID), p.Name, p.ImageURL, p.ImageSHA256,
			dash(p.Description), p.UpdatedAt.Format(time.RFC3339))
	}
	if len(profiles) == 0 {
		fprintln(tw, "(no profiles found)\t\t\t\t\t")
	}
	_ = tw.Flush()
	fprintf(w, "\n%d profile(s)\n", len(profiles))
}

func runProfilesCreate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("profiles create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit the created profile as JSON")
	name := fs.String("name", "", "profile name (required)")
	imageURL := fs.String("image-url", "", "image URL (required)")
	imageSHA256 := fs.String("image-sha256", "", "image sha256, 64 hex chars (required)")
	description := fs.String("description", "", "free-form profile description")
	seedUserData := fs.String("seed-user-data", "", "cloud-init user-data Go template (inline)")
	seedUserDataFile := fs.String("seed-user-data-file", "", "path to a file whose contents become --seed-user-data")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl profiles create --name NAME --image-url URL --image-sha256 HEX [--description TEXT] [--seed-user-data TMPL | --seed-user-data-file PATH] [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("profiles create: unexpected argument %q", fs.Arg(0))
	}
	if *name == "" || *imageURL == "" || *imageSHA256 == "" {
		fs.Usage()
		return newUsageError("profiles create: --name, --image-url, and --image-sha256 are required")
	}
	if *seedUserData != "" && *seedUserDataFile != "" {
		fs.Usage()
		return newUsageError("profiles create: --seed-user-data and --seed-user-data-file are mutually exclusive")
	}
	seed := *seedUserData
	if *seedUserDataFile != "" {
		b, err := os.ReadFile(*seedUserDataFile)
		if err != nil {
			return newUsageError("profiles create: reading --seed-user-data-file: %v", err)
		}
		seed = string(b)
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	prof, err := newClient(*server).CreateProfile(ctx, createProfileRequest{
		Name:         *name,
		ImageURL:     *imageURL,
		ImageSHA256:  *imageSHA256,
		SeedUserData: seed,
		Description:  *description,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, prof)
	}
	fprintf(stdout, "profile %s created (id=%s)\n", prof.Name, prof.ID)
	return nil
}
