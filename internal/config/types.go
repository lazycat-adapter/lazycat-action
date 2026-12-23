package config

import (
	"strings"
	"time"

	"github.com/wcaqrl/lazycat-action/internal/platform"
)

type Strategy string

const (
	StrategyPull    Strategy = "pull"
	StrategyPublish Strategy = "publish"
)

type VersionSourceType string

const (
	VersionSourceGit   VersionSourceType = "git"
	VersionSourceImage VersionSourceType = "image"
)

type Config struct {
	Version   int       `yaml:"version"`
	Project   Project   `yaml:"project"`
	Source    Source    `yaml:"source"`
	Changelog Changelog `yaml:"changelog"`
	State     State     `yaml:"state"`
	Update    Update    `yaml:"update"`
	Build     Build     `yaml:"build"`
	Images    []Image   `yaml:"images"`
	Stores    Stores    `yaml:"stores"`
}

type State struct {
	File string `yaml:"file"`
}

// Changelog selects Git history, a release body, or an adapter-owned command.
// Commands can validate vendor release APIs before any image is copied.
type Changelog struct {
	Mode       string `yaml:"mode"`
	GitURL     string `yaml:"git_url"`
	AuthRef    string `yaml:"auth_ref"`
	MaxCommits int    `yaml:"max_commits"`
	Command    string `yaml:"command"`
	// WorkingDirectory is supplied by the pipeline, never by YAML.
	WorkingDirectory string `yaml:"-"`
}

type SourceKind string

const (
	SourceKindGit SourceKind = "git"
	SourceKindOCI SourceKind = "oci"
)

type Source struct {
	Kind    SourceKind   `yaml:"kind"`
	URL     string       `yaml:"url"`
	Image   string       `yaml:"image"`
	AuthRef string       `yaml:"auth_ref"`
	Select  SourceSelect `yaml:"select"`
}

type SourceSelect struct {
	Strategy     string `yaml:"strategy"`
	Branch       string `yaml:"branch"`
	TagRegex     string `yaml:"tag_regex"`
	ExcludeRegex string `yaml:"exclude_regex"`
	Channel      string `yaml:"channel"`
	Sort         string `yaml:"sort"`
	// Numeric sorting keeps vendor build components (for example Plex's fourth
	// component) separate from the three-component application SemVer mapping.
	VersionRegex    string `yaml:"version_regex"`
	VersionTemplate string `yaml:"version_template"`
	// MajorOffset shifts the LPK application SemVer major version upward while
	// preserving upstream source_version and tag for images and changelogs.
	MajorOffset int `yaml:"major_offset,omitempty"`
}

type Project struct {
	Root        string `yaml:"root"`
	BuildConfig string `yaml:"build_config"`
	PackageFile string `yaml:"package_file"`
	Output      string `yaml:"output"`
	TargetArch  string `yaml:"target_arch"`
}

func (project Project) Target() platform.Target {
	arch := strings.ToLower(strings.TrimSpace(project.TargetArch))
	if arch == "" {
		arch = platform.DefaultTargetArch
	}
	return platform.Target{OS: platform.TargetOS, Arch: arch}
}

type Update struct {
	Strategy       Strategy      `yaml:"strategy"`
	AllowDowngrade bool          `yaml:"allow_downgrade"`
	VersionSource  VersionSource `yaml:"version_source"`
}

type VersionSource struct {
	Type  VersionSourceType `yaml:"type"`
	Image string            `yaml:"image"`
	Bump  string            `yaml:"bump"`
}

type Build struct {
	Toolchains     []Toolchain `yaml:"toolchains"`
	RunBuildScript *bool       `yaml:"run_buildscript"`
	Prepare        Prepare     `yaml:"prepare"`
	Smoke          Smoke       `yaml:"smoke"`
	CompatCheck    string      `yaml:"compat_check"`
}

// Smoke configures an opt-in post-build smoke test command executed before
// committing packaging changes or uploading to the store.
type Smoke struct {
	Enabled bool          `yaml:"enabled"`
	Command string        `yaml:"command"`
	Timeout time.Duration `yaml:"timeout"`
}

type Prepare struct {
	Mode       string            `yaml:"mode"`
	Command    string            `yaml:"command"`
	Context    string            `yaml:"context"`
	Dockerfile string            `yaml:"dockerfile"`
	Output     string            `yaml:"output_image"`
	BuildArgs  map[string]string `yaml:"build_args"`
}

type Toolchain struct {
	Kind    string `yaml:"kind"`
	Version string `yaml:"version"`
}

type Image struct {
	ID              string   `yaml:"id"`
	Target          string   `yaml:"target"`
	Service         string   `yaml:"service"`
	Source          string   `yaml:"source"`
	Channel         string   `yaml:"channel"`
	Sort            string   `yaml:"sort"`
	TagRegex        string   `yaml:"tag_regex"`
	ExcludeRegex    string   `yaml:"exclude_regex"`
	VersionRegex    string   `yaml:"version_regex"`
	VersionTemplate string   `yaml:"version_template"`
	MaxTags         int      `yaml:"max_tags"`
	MaxMatchingTags int      `yaml:"max_matching_tags"`
	Delivery        Delivery `yaml:"delivery"`
}

type Delivery struct {
	Mode               string        `yaml:"mode"`
	ImageTemplate      string        `yaml:"image_template"`
	CopySource         string        `yaml:"copy_source"`
	StagingImage       string        `yaml:"staging_image"`
	RequireDigestMatch bool          `yaml:"require_digest_match"`
	CopyTimeout        time.Duration `yaml:"copy_timeout"`
	CopyIdleTimeout    time.Duration `yaml:"copy_idle_timeout"`
}

// CopyTimeouts keeps old recipes bounded without imposing short limits on large
// images. A smaller total automatically caps the omitted idle default.
func (delivery Delivery) CopyTimeouts() (total, idle time.Duration) {
	total, idle = delivery.CopyTimeout, delivery.CopyIdleTimeout
	if total == 0 {
		total = time.Hour
	}
	if idle == 0 {
		idle = min(20*time.Minute, total)
	}
	return total, idle
}

type Stores struct {
	Official OfficialStore `yaml:"official"`
}

type OfficialStore struct {
	Enabled                bool                `yaml:"enabled"`
	SkipIfVersionExists    bool                `yaml:"skip_if_version_exists"`
	ContinueIfNewerVersion *bool               `yaml:"continue_if_newer_version"`
	CreateIfMissing        bool                `yaml:"create_if_missing"`
	Locales                []string            `yaml:"changelog_locales"` // Legacy hint when changelog language is ambiguous.
	Application            OfficialApplication `yaml:"application"`
	Retry                  OfficialRetry       `yaml:"retry"`
}

func (store OfficialStore) ShouldContinueIfNewerVersion() bool {
	return store.ContinueIfNewerVersion == nil || *store.ContinueIfNewerVersion
}

type OfficialRetry struct {
	Enabled      *bool         `yaml:"enabled"`
	MaxAttempts  int           `yaml:"max_attempts"`
	InitialDelay time.Duration `yaml:"initial_delay"`
	MaxDelay     time.Duration `yaml:"max_delay"`
}

func (retry OfficialRetry) ShouldRetry() bool {
	return retry.Enabled == nil || *retry.Enabled
}

type OfficialApplication struct {
	Language              string   `yaml:"language"`
	Name                  string   `yaml:"name"`
	Brief                 string   `yaml:"brief"`
	Description           string   `yaml:"description"`
	Keywords              string   `yaml:"keywords"`
	Source                string   `yaml:"source"`
	SourceAuthor          string   `yaml:"source_author"`
	SupportPC             bool     `yaml:"support_pc"`
	SupportMobile         bool     `yaml:"support_mobile"`
	ScreenshotPCFiles     []string `yaml:"screenshot_pc_files"`
	ScreenshotMobileFiles []string `yaml:"screenshot_mobile_files"`
}

func (application OfficialApplication) HasSubmissionInfo() bool {
	return application.Brief != "" || application.Description != "" || application.Keywords != "" ||
		application.SupportPC || application.SupportMobile || len(application.ScreenshotPCFiles) > 0 || len(application.ScreenshotMobileFiles) > 0
}

func (build Build) ShouldRunBuildScript() bool {
	return build.RunBuildScript == nil || *build.RunBuildScript
}
