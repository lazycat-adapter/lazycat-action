package source_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/wcaqrl/lazycat-action/internal/config"
	"github.com/wcaqrl/lazycat-action/internal/source"
)

func TestGitRunnerDiscoversRemoteDefaultBranch(t *testing.T) {
	var calls [][]string
	runner := source.GitRunner{Run: func(_ context.Context, args, environment []string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if !contains(environment, "GIT_TERMINAL_PROMPT=0") {
			t.Fatalf("environment=%v", environment)
		}
		if reflect.DeepEqual(args, []string{"ls-remote", "--symref", "git@gitee.com:acme/app.git", "HEAD"}) {
			return []byte("ref: refs/heads/master\tHEAD\n1111111111111111111111111111111111111111\tHEAD\n"), nil
		}
		return []byte("2222222222222222222222222222222222222222\trefs/heads/master\n"), nil
	}}
	candidate, err := runner.Discover(t.Context(), config.Source{
		Kind: config.SourceKindGit, URL: "git@gitee.com:acme/app.git",
		Select: config.SourceSelect{Strategy: "branch-head", Branch: "auto"},
	}, "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Branch != "master" || candidate.Ref != "refs/heads/master" || candidate.Revision != strings.Repeat("2", 40) || candidate.Version != "" {
		t.Fatalf("candidate=%#v", candidate)
	}
	if len(calls) != 2 {
		t.Fatalf("calls=%v", calls)
	}
}

func TestGitRunnerSelectsHighestStableSemVerTagAndPeeledCommit(t *testing.T) {
	runner := source.GitRunner{Run: func(_ context.Context, args, _ []string) ([]byte, error) {
		if !reflect.DeepEqual(args, []string{"ls-remote", "--tags", "https://github.com/acme/app.git"}) {
			t.Fatalf("args=%v", args)
		}
		return []byte(strings.Join([]string{
			strings.Repeat("1", 40) + "\trefs/tags/v1.2.0",
			strings.Repeat("2", 40) + "\trefs/tags/v1.3.0",
			strings.Repeat("3", 40) + "\trefs/tags/v1.3.0^{}",
			strings.Repeat("4", 40) + "\trefs/tags/v2.0.0-beta.1",
		}, "\n")), nil
	}}
	candidate, err := runner.Discover(t.Context(), config.Source{
		Kind: config.SourceKindGit, URL: "https://github.com/acme/app.git",
		Select: config.SourceSelect{Strategy: "semver-tag", TagRegex: `^v[0-9]+\.[0-9]+\.[0-9]+$`},
	}, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Version != "1.3.0" || candidate.Tag != "v1.3.0" || candidate.Revision != strings.Repeat("3", 40) {
		t.Fatalf("candidate=%#v", candidate)
	}
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func TestGitRunnerMapsCalendarBuildTagsToStableVersions(t *testing.T) {
	runner := source.GitRunner{Run: func(_ context.Context, _, _ []string) ([]byte, error) {
		return []byte(strings.Join([]string{
			strings.Repeat("1", 40) + "\trefs/tags/v2026.09.06-9.1111111",
			strings.Repeat("2", 40) + "\trefs/tags/v2026.09.06-10.3333333",
			strings.Repeat("3", 40) + "\trefs/tags/v2026.09.06-10.3333333^{}",
			strings.Repeat("4", 40) + "\trefs/tags/v2026.09.06-11.4444444-beta",
		}, "\n")), nil
	}}
	candidate, err := runner.Discover(t.Context(), config.Source{
		Kind: config.SourceKindGit, URL: "https://github.com/DIYgod/RSSHub.git",
		Select: config.SourceSelect{Strategy: "release", Channel: "stable",
			TagRegex:        `^v[0-9]{4}\.[0-9]{2}\.[0-9]{2}-[0-9]+\.[a-f0-9]{7}$`,
			VersionRegex:    `^v(?P<version>(?P<year>[0-9]{4})\.(?P<month>[0-9]{2})\.[0-9]{2}-(?P<build>[0-9]+)\.[a-f0-9]{7})$`,
			VersionTemplate: "{year}.{month}.{build}"},
	}, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Version != "2026.9.10" || candidate.Tag != "v2026.09.06-10.3333333" || candidate.Revision != strings.Repeat("3", 40) {
		t.Fatalf("candidate=%#v", candidate)
	}
}

func TestGitRunnerAppliesMajorOffsetPreservingSourceIdentity(t *testing.T) {
	t.Run("0.21.6 shifts to 1.21.6", func(t *testing.T) {
		runner := source.GitRunner{Run: func(_ context.Context, _, _ []string) ([]byte, error) {
			return []byte(strings.Repeat("a", 40) + "\trefs/tags/v0.21.6\n"), nil
		}}
		candidate, err := runner.Discover(t.Context(), config.Source{
			Kind: config.SourceKindGit, URL: "https://github.com/getpaseo/paseo.git",
			Select: config.SourceSelect{Strategy: "semver-tag", MajorOffset: 1},
		}, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		if candidate.Version != "0.21.6" || candidate.Tag != "v0.21.6" || candidate.ApplicationVersion != "1.21.6" {
			t.Fatalf("candidate=%#v", candidate)
		}
	})
	t.Run("1.0.0 shifts to 2.0.0", func(t *testing.T) {
		runner := source.GitRunner{Run: func(_ context.Context, _, _ []string) ([]byte, error) {
			return []byte(strings.Repeat("b", 40) + "\trefs/tags/v1.0.0\n"), nil
		}}
		candidate, err := runner.Discover(t.Context(), config.Source{
			Kind: config.SourceKindGit, URL: "https://github.com/acme/app.git",
			Select: config.SourceSelect{Strategy: "semver-tag", MajorOffset: 1},
		}, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		if candidate.Version != "1.0.0" || candidate.Tag != "v1.0.0" || candidate.ApplicationVersion != "2.0.0" {
			t.Fatalf("candidate=%#v", candidate)
		}
	})
	t.Run("mapped tag applies major_offset", func(t *testing.T) {
		runner := source.GitRunner{Run: func(_ context.Context, _, _ []string) ([]byte, error) {
			return []byte(strings.Repeat("c", 40) + "\trefs/tags/v2026.09.06-10.3333333\n"), nil
		}}
		candidate, err := runner.Discover(t.Context(), config.Source{
			Kind: config.SourceKindGit, URL: "https://github.com/DIYgod/RSSHub.git",
			Select: config.SourceSelect{Strategy: "release", Channel: "stable",
				TagRegex:        `^v[0-9]{4}\.[0-9]{2}\.[0-9]{2}-[0-9]+\.[a-f0-9]{7}$`,
				VersionRegex:    `^v(?P<version>(?P<year>[0-9]{4})\.(?P<month>[0-9]{2})\.[0-9]{2}-(?P<build>[0-9]+)\.[a-f0-9]{7})$`,
				VersionTemplate: "{year}.{month}.{build}",
				MajorOffset:     1},
		}, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		if candidate.Version != "2026.9.10" || candidate.Tag != "v2026.09.06-10.3333333" || candidate.ApplicationVersion != "2027.9.10" {
			t.Fatalf("candidate=%#v", candidate)
		}
	})
}
