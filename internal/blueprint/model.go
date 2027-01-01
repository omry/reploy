package blueprint

import (
	"fmt"
	"strings"
	"time"

	"github.com/omry/reploy/internal/toolrequest"
)

// Document is the fully resolved schema-1 blueprint consumed by Reploy.
// Parsing retains lazy expressions separately and produces this typed form only
// when the values required by the current operation are available.
type Document struct {
	Blueprint   Metadata
	Environment Environment
	Docker      Docker
}

type Metadata struct {
	Schema         int
	Version        string
	RequiresReploy string
	Compatibility  Compatibility
}

type Environment struct {
	ID            string
	ControlScript string
	Vars          map[string]any
	Base          BaseComponent
	Packages      EnvironmentPackages
	Applications  map[string]Application
	// Components is a derived provider-contribution projection used while the
	// provider internals migrate to first-class contribution identities.
	Components      map[string]Component `json:"-"`
	AllowConcurrent ConcurrentRunPolicy
	Runtime         EnvironmentRuntime
	Terminal        Terminal
	Install         Install
	Mounts          map[string]EnvironmentMount
	Commands        map[string]Command
	Workload        *Workload
	// Settings holds validated operational settings. It never enters build,
	// package, runtime-policy or startup-verifier inputs. All-default settings
	// normalize to nil so existing resolved blueprint bytes are unchanged.
	Settings *EnvironmentSettings `json:"Settings,omitempty"`
}

type EnvironmentRuntime struct {
	User            string
	Network         RuntimeNetwork
	IdentityMapping *IdentityMappingV1 `json:"IdentityMapping,omitempty"`
	IdentityPolicy  *IdentityPolicyV1  `json:"IdentityPolicy,omitempty"`
}

type NetworkAccess string

const (
	NetworkAccessDeny  NetworkAccess = "deny"
	NetworkAccessAllow NetworkAccess = "allow"
)

type AmbiguousNetworkAccess string

const (
	AmbiguousNetworkAccessRequireBoth AmbiguousNetworkAccess = "require-both"
	AmbiguousNetworkAccessAllow       AmbiguousNetworkAccess = "allow"
)

type RuntimeNetwork struct {
	Public    NetworkAccess
	Local     NetworkAccess
	Ambiguous AmbiguousNetworkAccess
}

type EnvironmentPackages struct {
	OS []APTPackageRequest
}

type Application struct {
	Packages    ApplicationPackages
	Options     map[string]ApplicationOption
	Executables map[string]Executable
}

type ApplicationPackages struct {
	OS          []APTPackageRequest
	Python      *PythonComponent
	Tools       []toolrequest.CanonicalRequirementGroupV1
	ToolSources map[string][]string `json:"-"`
}

type ApplicationOption struct {
	Description string
	Packages    ApplicationOptionPackages
}

type ApplicationOptionPackages struct {
	OS     []APTPackageRequest
	Python *PythonOptionPackages
}

type PythonOptionPackages struct {
	Requirements []string
}

type ConcurrentRunPolicy string

const (
	ConcurrentRunAuto ConcurrentRunPolicy = "auto"
	ConcurrentRunYes  ConcurrentRunPolicy = "yes"
	ConcurrentRunNo   ConcurrentRunPolicy = "no"
)

type Terminal struct {
	ColorEnv string
}

type ComponentType string

const (
	ComponentTypeBase   ComponentType = "base"
	ComponentTypePython ComponentType = "python"
	ComponentTypeAPT    ComponentType = "apt"
)

type Component struct {
	Type        ComponentType
	Base        *BaseComponent
	Python      *PythonComponent
	APT         *APTComponent
	Options     map[string]ComponentOption
	Executables map[string]Executable
}

type BaseComponent struct {
	Image   string
	Exports map[string]BaseExecutableExport
}

type BaseExecutableExport struct {
	Executable string
}

type PythonComponent struct {
	Interpreter  CommandRequirement
	Requirements []string
}

type APTComponent struct {
	Packages []APTPackageRequest
}

type ComponentOption struct {
	Description        string
	PythonRequirements []string
	APTPackages        []APTPackageRequest
}

type EnvironmentMount struct {
	Target       string
	Writable     bool
	UpdatePolicy UpdatePolicy
	MountMetadata
	Directories map[string]MountMetadata `json:",omitempty"`
	Files       map[string]MountMetadata `json:",omitempty"`
}

type UpdatePolicy string

const (
	UpdatePreserve  UpdatePolicy = "preserve"
	UpdateReplace   UpdatePolicy = "replace"
	UpdateUnmanaged UpdatePolicy = "unmanaged"
)

type Executable struct {
	Source     string
	Binary     string
	Role       string `json:",omitempty"`
	Order      []ArgumentSegment
	ArgvPrefix []string
	ArgvSuffix []string
}

type ArgumentSegment string

const (
	ArgumentBinary    ArgumentSegment = "binary"
	ArgumentPrefix    ArgumentSegment = "prefix"
	ArgumentCommand   ArgumentSegment = "command"
	ArgumentForwarded ArgumentSegment = "forwarded"
	ArgumentSuffix    ArgumentSegment = "suffix"
)

var DefaultArgumentOrder = []ArgumentSegment{
	ArgumentBinary,
	ArgumentPrefix,
	ArgumentCommand,
	ArgumentForwarded,
	ArgumentSuffix,
}

type Command struct {
	Executable      string
	Trigger         []string
	NativeCommand   bool
	DeployedCommand bool
	ForwardFlags    []string
	Argv            []string
	Order           []ArgumentSegment
	Mounts          map[string]CommandMountOverride `json:",omitempty"`
}

type CommandMountOverride struct {
	Writable bool
}

func (environment Environment) ResolveExecutableProfile(reference string) (string, Executable, bool) {
	applicationName, profileName, found := strings.Cut(reference, ".")
	if !found || applicationName == "" || profileName == "" || strings.Contains(profileName, ".") {
		return "", Executable{}, false
	}
	application, found := environment.Applications[applicationName]
	if !found {
		return "", Executable{}, false
	}
	profile, found := application.Executables[profileName]
	if !found {
		return "", Executable{}, false
	}
	return ApplicationContributionID(applicationName, profile.Source), profile, true
}

type Workload struct {
	Command   string
	Endpoints map[string]Endpoint
	Runtime   RuntimeEvents
}

type Endpoint struct {
	Scheme    string
	Port      int
	Readiness *Readiness
}

type Readiness struct {
	Path      string
	Timeout   time.Duration
	Interval  time.Duration
	TLSVerify bool
}

const (
	DefaultReadinessTimeout  = 30 * time.Second
	DefaultReadinessInterval = time.Second
)

type RuntimeEvents struct {
	BeforeStart []Step
	AfterStart  []Step
	BeforeStop  []Step
	AfterStop   []Step
}

type Step struct {
	Requires Requirements
	Actions  []Action
}

type Requirements struct {
	Endpoints []string
}

type Action struct {
	Environment []string
}

type Install struct {
	Target       InstallTarget
	System       SystemInstall
	AfterInstall []Step
	Success      InstallSuccess
}

type InstallTarget struct {
	DefaultPath  string
	DefaultPaths map[string]string
}

type SystemInstall struct {
	Account SystemAccount
}

type SystemAccount struct {
	User      string
	Group     string
	OnMissing string
}

type InstallSuccess struct {
	Lines []string
}

type Docker struct {
	Image    string
	Mounts   map[string]DockerMount
	Workload *DockerWorkload
}

type MountMode string

const (
	MountManagedBind MountMode = "managed-bind"
	MountBind        MountMode = "bind"
	MountVolume      MountMode = "volume"
	MountTmpfs       MountMode = "tmpfs"
)

type DockerMount struct {
	Extends  string
	Mode     MountMode
	Source   string
	Name     string
	Contract EnvironmentMount
}

type DockerWorkload struct {
	Restart   string
	Endpoints map[string]DockerEndpoint
}

type DockerEndpoint struct {
	Extends  string
	Bind     Bind
	Publish  Publication
	Endpoint Endpoint
}

type Bind struct {
	Address string
}

type Publication struct {
	Address  string
	Staging  int
	Deployed int
}

type Phase string

const (
	PhaseStaged    Phase = "staged"
	PhaseInstalled Phase = "installed"
)

type InstallScope string

const (
	InstallScopeUser   InstallScope = "user"
	InstallScopeSystem InstallScope = "system"
)

const (
	// DefaultRunHistoryLimit is the retained settled-run count when a blueprint
	// does not configure environment.settings.run_history.limit.
	DefaultRunHistoryLimit = 100
	// MaxRunHistoryLimit bounds the configured settled-run count.
	MaxRunHistoryLimit = 1000
	// MaxRunHistoryAgeSeconds bounds max_age at 3650 days.
	MaxRunHistoryAgeSeconds int64 = 3650 * 24 * 60 * 60
)

// EnvironmentSettings holds validated operational settings that do not change
// the environment image, packages, runtime policy or startup verification.
type EnvironmentSettings struct {
	RunHistory *RunHistorySettings `json:"RunHistory,omitempty"`
}

// RunHistorySettings bounds retained terminal app-run history. A zero
// MaxAgeSeconds means no age limit.
type RunHistorySettings struct {
	Limit         int
	MaxAgeSeconds int64 `json:"MaxAgeSeconds,omitempty"`
}

// EffectiveRunHistory returns the run-history settings with defaults applied.
func (environment Environment) EffectiveRunHistory() RunHistorySettings {
	if environment.Settings == nil || environment.Settings.RunHistory == nil {
		return RunHistorySettings{Limit: DefaultRunHistoryLimit}
	}
	return *environment.Settings.RunHistory
}

// canonicalEnvironmentSettings validates settings and returns their canonical
// form, which is nil when every value is the default.
func canonicalEnvironmentSettings(settings *EnvironmentSettings) (*EnvironmentSettings, error) {
	if settings == nil || settings.RunHistory == nil {
		return nil, nil
	}
	history := *settings.RunHistory
	if history.Limit < 0 || history.Limit > MaxRunHistoryLimit {
		return nil, fmt.Errorf("environment.settings.run_history.limit must be between 0 and %d", MaxRunHistoryLimit)
	}
	if history.MaxAgeSeconds < 0 || history.MaxAgeSeconds > MaxRunHistoryAgeSeconds {
		return nil, fmt.Errorf("environment.settings.run_history.max_age must be a positive duration of at most 3650d")
	}
	if history.Limit == DefaultRunHistoryLimit && history.MaxAgeSeconds == 0 {
		return nil, nil
	}
	return &EnvironmentSettings{RunHistory: &history}, nil
}
