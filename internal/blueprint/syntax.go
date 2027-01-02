package blueprint

import (
	"bytes"
	"fmt"
	"io"
	"runtime"
	"slices"

	"github.com/omry/reploy/internal/toolrequest"
	"gopkg.in/yaml.v3"
)

// Syntax is the structurally decoded blueprint before interpolation, extends,
// defaults, and cross-reference resolution.
type Syntax struct {
	Blueprint   MetadataSyntax    `yaml:"blueprint"`
	Environment EnvironmentSyntax `yaml:"environment"`
	Docker      DockerSyntax      `yaml:"docker"`
}

type MetadataSyntax struct {
	Schema         int                 `yaml:"schema"`
	Version        string              `yaml:"version"`
	RequiresReploy string              `yaml:"requires_reploy"`
	Compatibility  CompatibilitySyntax `yaml:"compatibility"`
}

type CompatibilitySyntax struct {
	Platforms []string `yaml:"platforms"`
}

type EnvironmentSyntax struct {
	ID              string                       `yaml:"id"`
	ControlScript   string                       `yaml:"control_script"`
	Vars            map[string]any               `yaml:"vars"`
	Base            BaseSyntax                   `yaml:"base"`
	Packages        EnvironmentPackagesSyntax    `yaml:"packages"`
	Applications    map[string]ApplicationSyntax `yaml:"applications"`
	AllowConcurrent string                       `yaml:"allow_concurrent"`
	Runtime         EnvironmentRuntimeSyntax     `yaml:"runtime"`
	Terminal        TerminalSyntax               `yaml:"terminal"`
	Install         InstallSyntax                `yaml:"install"`
	Mounts          map[string]MountSyntax       `yaml:"mounts"`
	Commands        map[string]CommandSyntax     `yaml:"commands"`
	Workload        *WorkloadSyntax              `yaml:"workload"`
	// SettingsNode receives the raw settings value, explicit null included;
	// Decode validates it and fills Settings.
	SettingsNode yaml.Node                  `yaml:"settings"`
	Settings     *EnvironmentSettingsSyntax `yaml:"-"`
}

// EnvironmentSettingsSyntax admits only known, typed operational settings.
type EnvironmentSettingsSyntax struct {
	RunHistory *RunHistorySettingsSyntax `yaml:"run_history"`
}

type RunHistorySettingsSyntax struct {
	Limit  *int    `yaml:"limit"`
	MaxAge *string `yaml:"max_age"`
}

type EnvironmentRuntimeSyntax struct {
	User             string               `yaml:"user"`
	Network          RuntimeNetworkSyntax `yaml:"network"`
	IdentityMapping  *IdentityMappingV1   `yaml:"identity_mapping,omitempty"`
	IdentityPolicy   *IdentityPolicyV1    `yaml:"identity_policy,omitempty"`
	UserFieldPresent bool                 `yaml:"-"`
}

type RuntimeNetworkSyntax struct {
	Public    string `yaml:"public"`
	Local     string `yaml:"local"`
	Ambiguous string `yaml:"ambiguous"`
}

type TerminalSyntax struct {
	ColorEnv string `yaml:"color_env"`
}

type BaseSyntax struct {
	Image   string                            `yaml:"image"`
	Exports map[string]ExecutableExportSyntax `yaml:"exports"`
}

type EnvironmentPackagesSyntax struct {
	OS []APTPackageRequestSyntax `yaml:"os"`
}

type ApplicationSyntax struct {
	Packages    ApplicationPackagesSyntax          `yaml:"packages"`
	Options     map[string]ApplicationOptionSyntax `yaml:"options"`
	Executables map[string]ExecutableSyntax        `yaml:"executables"`
}

type ApplicationPackagesSyntax struct {
	OS     []APTPackageRequestSyntax `yaml:"os"`
	Python *PythonPackagesSyntax     `yaml:"python"`
	Tools  []toolrequest.SyntaxV1    `yaml:"tools"`

	// ToolsFieldPresent distinguishes omission from an explicit YAML null.
	ToolsFieldPresent bool `yaml:"-"`
}

type PythonPackagesSyntax struct {
	Interpreter  *CommandRequirementSyntax `yaml:"interpreter"`
	Requirements []string                  `yaml:"requirements"`
}

type ApplicationOptionSyntax struct {
	Description string                    `yaml:"description"`
	Packages    ApplicationPackagesSyntax `yaml:"packages"`
}

type ExecutableExportSyntax struct {
	Executable string `yaml:"executable"`
}

type CommandRequirementSyntax struct {
	Command  string `yaml:"command"`
	Version  string `yaml:"version"`
	Supplier string `yaml:"supplier"`
}

type APTPackageRequestSyntax struct {
	Package string                            `yaml:"package"`
	Exports map[string]ExecutableExportSyntax `yaml:"exports"`
}

type MountSyntax struct {
	Target        string `yaml:"target"`
	Writable      any    `yaml:"writable"`
	UpdatePolicy  string `yaml:"update_policy"`
	MountMetadata `yaml:",inline"`
	Directories   map[string]MountMetadata `yaml:"directories"`
	Files         map[string]MountMetadata `yaml:"files"`
}

type ExecutableSyntax struct {
	Source     string   `yaml:"source"`
	Binary     string   `yaml:"binary"`
	Role       string   `yaml:"role"`
	Order      []string `yaml:"order"`
	ArgvPrefix []string `yaml:"argv_prefix"`
	ArgvSuffix []string `yaml:"argv_suffix"`
}

type CommandSyntax struct {
	Executable      string                        `yaml:"executable"`
	Trigger         []string                      `yaml:"trigger"`
	NativeCommand   any                           `yaml:"native_command"`
	DeployedCommand any                           `yaml:"deployed_command"`
	ForwardFlags    []string                      `yaml:"forward_flags"`
	Argv            []string                      `yaml:"argv"`
	Order           []string                      `yaml:"order"`
	Mounts          map[string]CommandMountSyntax `yaml:"mounts"`
}

type CommandMountSyntax struct {
	Writable any `yaml:"writable"`
}

type WorkloadSyntax struct {
	Command   string                    `yaml:"command"`
	Endpoints map[string]EndpointSyntax `yaml:"endpoints"`
	Runtime   RuntimeEventsSyntax       `yaml:"runtime"`
}

type EndpointSyntax struct {
	Scheme    string           `yaml:"scheme"`
	Port      any              `yaml:"port"`
	Readiness *ReadinessSyntax `yaml:"readiness"`
}

type ReadinessSyntax struct {
	Path      string `yaml:"path"`
	Timeout   string `yaml:"timeout"`
	Interval  string `yaml:"interval"`
	TLSVerify any    `yaml:"tls_verify"`
}

type RuntimeEventsSyntax struct {
	BeforeStart []StepSyntax `yaml:"before_start"`
	AfterStart  []StepSyntax `yaml:"after_start"`
	BeforeStop  []StepSyntax `yaml:"before_stop"`
	AfterStop   []StepSyntax `yaml:"after_stop"`
}

type StepSyntax struct {
	Requires RequirementsSyntax `yaml:"requires"`
	Actions  []ActionSyntax     `yaml:"actions"`
}

type RequirementsSyntax struct {
	Endpoints []string `yaml:"endpoints"`
}

type ActionSyntax struct {
	Environment []string `yaml:"environment"`
}

type InstallSyntax struct {
	Target       InstallTargetSyntax  `yaml:"target"`
	System       SystemInstallSyntax  `yaml:"system"`
	AfterInstall []StepSyntax         `yaml:"after_install"`
	Success      InstallSuccessSyntax `yaml:"success"`
}

type InstallTargetSyntax struct {
	DefaultPath  string            `yaml:"default_path"`
	DefaultPaths map[string]string `yaml:"default_paths"`
}

type SystemInstallSyntax struct {
	Account SystemAccountSyntax `yaml:"account"`
}

type SystemAccountSyntax struct {
	User      string `yaml:"user"`
	Group     string `yaml:"group"`
	OnMissing string `yaml:"on_missing"`
}

type InstallSuccessSyntax struct {
	Lines []string `yaml:"lines"`
}

type DockerSyntax struct {
	Mounts   map[string]DockerMountSyntax `yaml:"mounts"`
	Workload *DockerWorkloadSyntax        `yaml:"workload"`
}

type DockerMountSyntax struct {
	Extends string `yaml:"extends"`
	Mode    string `yaml:"mode"`
	Source  string `yaml:"source"`
	Name    string `yaml:"name"`
}

type DockerWorkloadSyntax struct {
	Restart   string                          `yaml:"restart"`
	Endpoints map[string]DockerEndpointSyntax `yaml:"endpoints"`
}

type DockerEndpointSyntax struct {
	Extends string            `yaml:"extends"`
	Bind    BindSyntax        `yaml:"bind"`
	Publish PublicationSyntax `yaml:"publish"`
}

type BindSyntax struct {
	Address string `yaml:"address"`
}

type PublicationSyntax struct {
	Address  string `yaml:"address"`
	Staging  any    `yaml:"staging"`
	Deployed any    `yaml:"deployed"`
}

func Decode(data []byte) (Syntax, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var source Syntax
	if err := decoder.Decode(&source); err != nil {
		return Syntax{}, fmt.Errorf("decode blueprint: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Syntax{}, fmt.Errorf("decode blueprint: multiple YAML documents are not supported")
		}
		return Syntax{}, fmt.Errorf("decode blueprint: %w", err)
	}
	if source.Blueprint.Schema != 1 {
		return Syntax{}, fmt.Errorf("blueprint.schema must be 1")
	}
	settings, err := validateSettings(&source.Environment.SettingsNode)
	if err != nil {
		return Syntax{}, fmt.Errorf("decode blueprint: %w", err)
	}
	source.Environment.Settings = settings
	// The raw node (with its comments and alias pointers) is decode-only. Drop
	// it so Resolve never clones or interpolates it.
	source.Environment.SettingsNode = yaml.Node{}
	return source, nil
}

// validateSettings checks the environment.settings value node that yaml.v3
// already resolved (aliased, tagged and merged keys included), and returns the
// typed settings. It validates values only: it rejects an explicit null, a
// non-mapping, a non-string or unknown key, and wrongly typed values, which
// typed decoding cannot distinguish from omitted fields.
func validateSettings(node *yaml.Node) (*EnvironmentSettingsSyntax, error) {
	if node.Kind == 0 {
		return nil, nil
	}
	entries, err := settingsMapping(node, "environment.settings", "run_history")
	if err != nil {
		return nil, err
	}
	settings := &EnvironmentSettingsSyntax{}
	value, present := entries["run_history"]
	if !present {
		return settings, nil
	}
	historyEntries, err := settingsMapping(&value, "environment.settings.run_history", "limit", "max_age")
	if err != nil {
		return nil, err
	}
	history := &RunHistorySettingsSyntax{}
	if limit, present := historyEntries["limit"]; present {
		resolved := resolveAliasNode(&limit)
		var number int
		if resolved.Kind != yaml.ScalarNode || resolved.ShortTag() != "!!int" || resolved.Decode(&number) != nil {
			return nil, fmt.Errorf("environment.settings.run_history.limit must be an integer")
		}
		history.Limit = &number
	}
	if maxAge, present := historyEntries["max_age"]; present {
		resolved := resolveAliasNode(&maxAge)
		var text string
		if resolved.Kind != yaml.ScalarNode || resolved.ShortTag() != "!!str" || resolved.Decode(&text) != nil {
			return nil, fmt.Errorf("environment.settings.run_history.max_age must be a duration string such as 30d or 1d12h")
		}
		history.MaxAge = &text
	}
	settings.RunHistory = history
	return settings, nil
}

// settingsMapping decodes a mapping node into its entries. yaml.v3 resolves
// key aliases, tags, !!binary keys and merge keys while doing so.
func settingsMapping(node *yaml.Node, path string, allowed ...string) (map[string]yaml.Node, error) {
	resolved := resolveAliasNode(node)
	if resolved == nil || resolved.Kind != yaml.MappingNode || resolved.ShortTag() != "!!map" {
		return nil, fmt.Errorf("%s must be a mapping", path)
	}
	var raw map[any]yaml.Node
	if err := decodeSettingsEntries(resolved, &raw, path); err != nil {
		return nil, err
	}
	entries := make(map[string]yaml.Node, len(raw))
	for key, value := range raw {
		name, ok := key.(string)
		if !ok {
			return nil, fmt.Errorf("%s must contain only named keys", path)
		}
		if !slices.Contains(allowed, name) {
			return nil, fmt.Errorf("%s has unknown field %q", path, name)
		}
		entries[name] = value
	}
	return entries, nil
}

// decodeSettingsEntries decodes a mapping node. yaml.v3 v3.0.1 panics when a
// merge source holds a composite (unhashable) key and the target map has
// interface keys; that input is a non-named key, so report it as one.
func decodeSettingsEntries(node *yaml.Node, out *map[any]yaml.Node, path string) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(runtime.Error); !ok {
				panic(recovered)
			}
			err = fmt.Errorf("%s must contain only named keys", path)
		}
	}()
	return node.Decode(out)
}

func resolveAliasNode(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}
