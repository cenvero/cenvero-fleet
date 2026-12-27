// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Structure tests for the release configuration that uses this tool: the
// workflows (hybrid signing, the weekly manifest re-signing, secrets only in
// the release environment) and .goreleaser.yml (the tool is never shipped;
// every archive gets an ML-DSA-87 signature).

type workflowStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

type workflowJob struct {
	If          string            `yaml:"if"`
	Environment string            `yaml:"environment"`
	Needs       yaml.Node         `yaml:"needs"`
	Permissions map[string]string `yaml:"permissions"`
	Concurrency struct {
		Group            string `yaml:"group"`
		CancelInProgress bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Steps []workflowStep `yaml:"steps"`
}

type workflow struct {
	On   map[string]yaml.Node   `yaml:"on"`
	Jobs map[string]workflowJob `yaml:"jobs"`
}

func repoText(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func loadWorkflow(t *testing.T, rel string) workflow {
	t.Helper()
	var wf workflow
	if err := yaml.Unmarshal([]byte(repoText(t, rel)), &wf); err != nil {
		t.Fatalf("%s does not parse: %v", rel, err)
	}
	return wf
}

func (j workflowJob) allRun() string {
	var b strings.Builder
	for _, step := range j.Steps {
		b.WriteString(step.Run)
		b.WriteString("\n")
	}
	return b.String()
}

func (j workflowJob) envValue(name string) (string, bool) {
	for _, step := range j.Steps {
		if v, ok := step.Env[name]; ok {
			return v, true
		}
	}
	return "", false
}

func (j workflowJob) usesSecret(name string) bool {
	for _, step := range j.Steps {
		for _, v := range step.Env {
			if strings.Contains(v, "secrets."+name) {
				return true
			}
		}
		if strings.Contains(step.Run, "secrets."+name) {
			return true
		}
	}
	return false
}

var signingSecrets = []string{"MINISIGN_SECRET_KEY", "MINISIGN_PASSWORD", "MINISIGN_PUBLIC_KEY", "RELEASE_MLDSA87_SECRET_KEY"}

func TestReleaseWorkflowSignsWithMLDSA87AndResignsTheManifest(t *testing.T) {
	t.Parallel()
	wf := loadWorkflow(t, ".github/workflows/release.yml")
	for _, event := range []string{"push", "schedule", "workflow_dispatch"} {
		if _, ok := wf.On[event]; !ok {
			t.Errorf("release.yml does not run on %s", event)
		}
	}

	// Adding the schedule must not start a release: every release job is
	// limited to tag pushes, and only resign-manifest runs on the schedule.
	for _, name := range []string{"goreleaser", "smoke-test", "update-manifest", "prepare-winget", "validate-winget", "dispatch-pages"} {
		job, ok := wf.Jobs[name]
		if !ok {
			t.Fatalf("release.yml has no %s job", name)
		}
		if !strings.Contains(job.If, "github.event_name == 'push'") || !strings.Contains(job.If, "refs/tags/v") {
			t.Errorf("%s is not limited to tag pushes (if: %q)", name, job.If)
		}
	}
	resign, ok := wf.Jobs["resign-manifest"]
	if !ok {
		t.Fatal("release.yml has no resign-manifest job")
	}
	if !strings.Contains(resign.If, "schedule") || !strings.Contains(resign.If, "workflow_dispatch") || strings.Contains(resign.If, "push") {
		t.Errorf("resign-manifest if: %q", resign.If)
	}
	if resign.Environment != "release" {
		t.Errorf("resign-manifest runs in environment %q", resign.Environment)
	}
	update := wf.Jobs["update-manifest"]
	if resign.Concurrency.Group == "" || resign.Concurrency.Group != update.Concurrency.Group || resign.Concurrency.CancelInProgress || update.Concurrency.CancelInProgress {
		t.Errorf("update-manifest and resign-manifest must share one non-cancelling concurrency group: %+v / %+v", update.Concurrency, resign.Concurrency)
	}
	resignRun := resign.allRun()
	for _, want := range []string{
		"./scripts/update-manifest.sh --resign",
		"./scripts/validate-release-manifest.sh --manifest-only",
		"public/manifest.json.minisig public/manifest.json.mldsa87.sig",
		"gh workflow run pages.yml",
		"go build -o",
	} {
		if !strings.Contains(resignRun, want) {
			t.Errorf("resign-manifest does not run %q", want)
		}
	}
	updateRun := update.allRun()
	for _, want := range []string{"FLEET_MANIFEST_MLDSA87_KEY_FILE", "FLEET_RELEASESIGN", "public/manifest.json.minisig public/manifest.json.mldsa87.sig", "./scripts/validate-release-manifest.sh"} {
		if !strings.Contains(updateRun, want) {
			t.Errorf("update-manifest does not use %q", want)
		}
	}

	goreleaser := wf.Jobs["goreleaser"]
	if v, _ := goreleaser.envValue("MLDSA87_KEY_FILE"); v != ".release/mldsa87.key" {
		t.Errorf("GoReleaser step MLDSA87_KEY_FILE = %q", v)
	}
	if !strings.Contains(goreleaser.allRun(), "go build -o .release/releasesign ./tools/releasesign") {
		t.Error("goreleaser job does not build .release/releasesign")
	}
	if !strings.Contains(goreleaser.allRun(), ".release/mldsa87.key") || !strings.Contains(goreleaser.allRun(), "shred -u") {
		t.Error("goreleaser job does not materialise and remove the ML-DSA-87 key")
	}
	smoke := wf.Jobs["smoke-test"].allRun()
	if !strings.Contains(smoke, ".mldsa87.sig") || !strings.Contains(smoke, "releasesign\" verify -purpose release-archive") {
		t.Error("smoke-test does not require and verify the ML-DSA-87 signatures")
	}
}

// The apps are released by a tag of their own, which must not start a release
// of fleet, and end up in the same manifest.
func TestTheAppsAreReleasedApartFromFleet(t *testing.T) {
	t.Parallel()
	tags := func(wf workflow) []string {
		var on struct {
			Tags []string `yaml:"tags"`
		}
		node := wf.On["push"]
		if err := node.Decode(&on); err != nil {
			t.Fatal(err)
		}
		return on.Tags
	}
	fleet, apps := loadWorkflow(t, ".github/workflows/release.yml"), loadWorkflow(t, ".github/workflows/release-apps.yml")
	if got := tags(fleet); !slices.Equal(got, []string{"v*"}) {
		t.Errorf("release.yml runs on the tags %v", got)
	}
	if got := tags(apps); !slices.Equal(got, []string{"app-v*"}) || len(apps.On) != 1 {
		t.Errorf("release-apps.yml runs on the tags %v and %d events", got, len(apps.On))
	}
	publish, update := apps.Jobs["publish"], fleet.Jobs["update-manifest"]
	if publish.Concurrency.Group != update.Concurrency.Group || publish.Concurrency.CancelInProgress {
		t.Errorf("two jobs could write the manifest at once: %+v / %+v", publish.Concurrency, update.Concurrency)
	}
	run := publish.allRun()
	at := -1
	for _, want := range []string{"./scripts/sign-release-artifact.sh", "-purpose release-archive", "./scripts/update-manifest.sh --app", "./scripts/validate-release-manifest.sh --app", "gh release create", "--latest=false", "git push origin HEAD:main"} {
		next := strings.Index(run, want)
		if next <= at {
			t.Errorf("publish does not run %q, or too early", want)
		}
		at = max(at, next)
	}
}

// FND-0352: signing secrets are only read in the protected release
// environment, never on a command line, and no secret is invented.
func TestSigningSecretsStayInTheReleaseEnvironment(t *testing.T) {
	t.Parallel()
	// Those of the apps: signing for macOS, and for Windows.
	apps := []string{"APPLE_CERTIFICATE", "APPLE_CERTIFICATE_PASSWORD", "APPLE_NOTARY_ISSUER", "APPLE_NOTARY_KEY", "APPLE_NOTARY_KEY_ID",
		"ARTIFACT_SIGNING_ACCOUNT", "ARTIFACT_SIGNING_ENDPOINT", "ARTIFACT_SIGNING_PROFILE", "AZURE_CLIENT_ID", "AZURE_TENANT_ID"}
	allowed := append([]string{"GITHUB_TOKEN", "HOMEBREW_TOKEN", "MINISIGN_PASSWORD", "MINISIGN_PUBLIC_KEY", "MINISIGN_SECRET_KEY", "RELEASE_MLDSA87_SECRET_KEY"}, apps...)
	secretRef := regexp.MustCompile(`secrets\.([A-Z0-9_]+)`)
	for _, rel := range []string{".github/workflows/release.yml", ".github/workflows/release-apps.yml", ".github/workflows/secrets-preflight.yml"} {
		wf := loadWorkflow(t, rel)
		for name, job := range wf.Jobs {
			for _, secret := range slices.Concat(signingSecrets, apps) {
				if job.usesSecret(secret) && job.Environment != "release" {
					t.Errorf("%s job %s reads %s outside the release environment", rel, name, secret)
				}
			}
			for _, step := range job.Steps {
				if strings.Contains(step.Run, "secrets.") {
					t.Errorf("%s job %s step %q puts a secret into its script; pass it through env", rel, name, step.Name)
				}
			}
		}
		for _, m := range secretRef.FindAllStringSubmatch(repoText(t, rel), -1) {
			if !slices.Contains(allowed, m[1]) {
				t.Errorf("%s uses an unexpected secret %s", rel, m[1])
			}
		}
	}

	preflight := loadWorkflow(t, ".github/workflows/secrets-preflight.yml")
	covered := regexp.MustCompile(`covered="([^"]*)"`).FindStringSubmatch(preflight.Jobs["workflows-valid"].allRun())
	if covered == nil || !slices.Contains(strings.Fields(covered[1]), "RELEASE_MLDSA87_SECRET_KEY") {
		t.Errorf("secrets-preflight does not cover RELEASE_MLDSA87_SECRET_KEY: %v", covered)
	}
	secrets := preflight.Jobs["release-secrets"]
	run := secrets.allRun()
	if !strings.Contains(run, "sign -key-env RELEASE_MLDSA87_SECRET_KEY") || !strings.Contains(run, "verify -purpose release-manifest") {
		t.Error("secrets-preflight has no ML-DSA-87 sign/verify round-trip")
	}
	if !strings.Contains(secrets.If, "github.event_name != 'push'") {
		t.Errorf("release-secrets runs on push (if: %q)", secrets.If)
	}
}

type goreleaserConfig struct {
	Builds []struct {
		ID   string `yaml:"id"`
		Main string `yaml:"main"`
	} `yaml:"builds"`
	Signs []struct {
		ID        string   `yaml:"id"`
		Artifacts string   `yaml:"artifacts"`
		Cmd       string   `yaml:"cmd"`
		Signature string   `yaml:"signature"`
		Stdin     string   `yaml:"stdin"`
		Args      []string `yaml:"args"`
	} `yaml:"signs"`
}

func TestGoreleaserShipsOnlyTheTwoBinariesAndSignsWithMLDSA87(t *testing.T) {
	t.Parallel()
	var cfg goreleaserConfig
	if err := yaml.Unmarshal([]byte(repoText(t, ".goreleaser.yml")), &cfg); err != nil {
		t.Fatal(err)
	}
	var mains []string
	for _, build := range cfg.Builds {
		mains = append(mains, build.Main)
	}
	sort.Strings(mains)
	if !slices.Equal(mains, []string{"./cmd/fleet", "./cmd/fleet-agent"}) {
		t.Fatalf("goreleaser builds %v; the release tool must never be shipped", mains)
	}
	found := false
	for _, sign := range cfg.Signs {
		if sign.Signature != "${artifact}.mldsa87.sig" {
			continue
		}
		found = true
		if sign.Artifacts != "archive" || sign.Cmd != "./.release/releasesign" {
			t.Errorf("ML-DSA-87 signs entry: %+v", sign)
		}
		joined := strings.Join(sign.Args, " ")
		if !strings.Contains(joined, "sign -key-file {{ .Env.MLDSA87_KEY_FILE }} -purpose release-archive -out ${signature} ${artifact}") {
			t.Errorf("ML-DSA-87 sign args: %v", sign.Args)
		}
		if strings.Contains(joined+sign.Stdin, "SECRET") {
			t.Errorf("the ML-DSA-87 signs entry passes key material: %+v", sign)
		}
	}
	if !found {
		t.Fatal(".goreleaser.yml has no ML-DSA-87 signs entry")
	}
}
