package main

import (
	"bytes"
	"go/build"
	"os"
	"path/filepath"
	"testing"

	"github.com/timfewi/ichnora/internal/cli"
	"github.com/timfewi/ichnora/internal/contract"
)

func TestReleaseVersion(t *testing.T) {
	flake, err := os.ReadFile(filepath.Join("..", "..", "flake.nix"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(flake, []byte(`version = "`+contract.ReleaseVersion+`";`)) {
		t.Fatalf("release %q differs from flake.nix", contract.ReleaseVersion)
	}
	var stdout, stderr bytes.Buffer
	if code := cli.Run([]string{"version"}, nil, &stdout, &stderr); code != 0 || stderr.Len() != 0 ||
		stdout.String() != contract.ReleaseVersion+" "+contract.Version+"\n" {
		t.Fatalf("version: exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}
}

func TestCommandPlatforms(t *testing.T) {
	// Go also sets the linux and darwin tags on their mobile counterparts.
	for _, platform := range []string{"linux", "darwin", "android", "ios", "freebsd", "plan9"} {
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = platform, "arm64", true
		included, err := ctx.MatchFile(".", "main.go")
		want := platform == "linux" || platform == "darwin"
		if err != nil || included != want {
			t.Errorf("%s: main.go included = %v, want %v: %v", platform, included, want, err)
		}
	}
}
