package blueprint

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const minimalBlueprint = `
blueprint:
  schema: 1
  version: 0.1.0
  requires_reploy: ">=NEXT"
  compatibility:
    platforms: [linux/amd64, linux/arm64]
environment:
  id: demo
  base:
    image: python:3.13-slim
  applications:
    application:
      packages:
        python:
          requirements: [demo-server]
      executables:
        server:
          source: python
          binary: demo-server
  mounts:
    data:
      target: /data
      writable: true
      update_policy: preserve
  commands:
    serve:
      executable: application.server
      argv: [serve]
  workload:
    command: serve
    endpoints:
      http:
        scheme: http
        port: 8080
docker:
  mounts:
    data:
      extends: environment.mounts.data
      mode: managed-bind
      source: data
  workload:
    endpoints:
      http:
        extends: environment.workload.endpoints.http
        bind: {address: 0.0.0.0}
        publish: {address: 127.0.0.1, staging: 18080, deployed: 8080}
`

func TestDecodeAcceptsEnvironmentSchema(t *testing.T) {
	source, err := Decode([]byte(minimalBlueprint))
	if err != nil {
		t.Fatal(err)
	}
	if source.Environment.ID != "demo" || source.Environment.Base.Image != "python:3.13-slim" || len(source.Blueprint.Compatibility.Platforms) != 2 {
		t.Fatalf("decoded source = %#v", source)
	}
}

func TestDecodeUsesSystemAccountTerminology(t *testing.T) {
	value := strings.Replace(minimalBlueprint, "  base:\n", "  install:\n    system:\n      account:\n        user: demo\n        group: demo\n        on_missing: create\n  base:\n", 1)
	source, err := Decode([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	if source.Environment.Install.System.Account != (SystemAccountSyntax{User: "demo", Group: "demo", OnMissing: "create"}) {
		t.Fatalf("system account = %#v", source.Environment.Install.System.Account)
	}
	document, err := Resolve(source)
	if err != nil {
		t.Fatal(err)
	}
	if document.Environment.Install.System.Account != (SystemAccount{User: "demo", Group: "demo", OnMissing: "create"}) {
		t.Fatalf("resolved system account = %#v", document.Environment.Install.System.Account)
	}

	legacy := strings.Replace(value, "      account:\n", "      run_as:\n", 1)
	if _, err := Decode([]byte(legacy)); err == nil || !strings.Contains(err.Error(), "field run_as not found") {
		t.Fatalf("legacy system run_as error = %v", err)
	}
}

func TestDecodeRejectsRemovedWorkspaceNode(t *testing.T) {
	value := strings.Replace(minimalBlueprint, "  base:\n", "  workspace:\n    root: ..\n    packages:\n      python:\n        demo-server: server\n  base:\n", 1)
	_, err := Decode([]byte(value))
	if err == nil || !strings.Contains(err.Error(), "field workspace not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsTranslationsAlias(t *testing.T) {
	value := strings.Replace(minimalBlueprint, "  base:\n", "  translations: {}\n  base:\n", 1)
	_, err := Decode([]byte(value))
	if err == nil || !strings.Contains(err.Error(), "field translations not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsEnvironmentExecutablesAlias(t *testing.T) {
	value := strings.Replace(minimalBlueprint, "  commands:\n", "  executables: {}\n  commands:\n", 1)
	_, err := Decode([]byte(value))
	if err == nil || !strings.Contains(err.Error(), "field executables not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsCommandMountAuthorityExpansion(t *testing.T) {
	value := strings.Replace(minimalBlueprint,
		"    serve:\n      executable: application.server\n      argv: [serve]\n",
		"    serve:\n      executable: application.server\n      argv: [serve]\n      mounts:\n        data:\n          writable: true\n          target: /other\n", 1)
	_, err := Decode([]byte(value))
	if err == nil || !strings.Contains(err.Error(), "field target not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsExecutableComponentField(t *testing.T) {
	value := strings.Replace(minimalBlueprint, "          binary: demo-server", "          component: application\n          binary: demo-server", 1)
	_, err := Decode([]byte(value))
	if err == nil || !strings.Contains(err.Error(), "field component not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsUnreleasedComponentsShape(t *testing.T) {
	value := strings.Replace(minimalBlueprint, "  applications:\n", "  components: {}\n  applications:\n", 1)
	_, err := Decode([]byte(value))
	if err == nil || !strings.Contains(err.Error(), "field components not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsLegacyEnvironmentMountFields(t *testing.T) {
	tests := []struct {
		name string
		old  string
		new  string
		want string
	}{
		{name: "paths", old: "  mounts:\n", new: "  paths:\n", want: "field paths not found"},
		{name: "container", old: "      target: /data\n", new: "      container: /data\n", want: "field container not found"},
		{name: "update", old: "      update_policy: preserve\n", new: "      update: preserve\n", want: "field update not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode([]byte(strings.Replace(minimalBlueprint, tt.old, tt.new, 1)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestDecodeRejectsRemovedAdditionalDockerMountRoots(t *testing.T) {
	value := strings.Replace(minimalBlueprint, "docker:\n", "docker:\n  additional_mount_roots: [/srv/demo]\n", 1)
	_, err := Decode([]byte(value))
	if err == nil || !strings.Contains(err.Error(), "field additional_mount_roots not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsUnknownField(t *testing.T) {
	_, err := Decode([]byte(strings.Replace(minimalBlueprint, "  id: demo\n", "  id: demo\n  surprise: true\n", 1)))
	if err == nil || !strings.Contains(err.Error(), "field surprise not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsDockerImage(t *testing.T) {
	_, err := Decode([]byte(strings.Replace(minimalBlueprint, "docker:\n", "docker:\n  image: python:3.13-slim\n", 1)))
	if err == nil || !strings.Contains(err.Error(), "field image not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsLegacyAppShape(t *testing.T) {
	_, err := Decode([]byte(minimalBlueprint + "app:\n  id: legacy\n"))
	if err == nil || !strings.Contains(err.Error(), "field app not found") {
		t.Fatalf("error = %v", err)
	}
}

func TestDecodeRejectsUnsupportedSchema(t *testing.T) {
	_, err := Decode([]byte(strings.Replace(minimalBlueprint, "schema: 1", "schema: 2", 1)))
	if err == nil || !strings.Contains(err.Error(), "blueprint.schema must be 1") {
		t.Fatalf("error = %v", err)
	}
}

func blueprintWithSettings(settings string) string {
	return strings.Replace(minimalBlueprint, "  base:\n", settings+"  base:\n", 1)
}

func TestDecodeRejectsMalformedRunHistorySettings(t *testing.T) {
	for name, settings := range map[string]string{
		"null settings":       "  settings:\n",
		"null run history":    "  settings:\n    run_history:\n",
		"null limit":          "  settings:\n    run_history:\n      limit: null\n",
		"float limit":         "  settings:\n    run_history:\n      limit: 1.5\n",
		"exponent limit":      "  settings:\n    run_history:\n      limit: 1e2\n",
		"string limit":        "  settings:\n    run_history:\n      limit: \"100\"\n",
		"null max age":        "  settings:\n    run_history:\n      max_age: null\n",
		"integer max age":     "  settings:\n    run_history:\n      max_age: 30\n",
		"unknown setting":     "  settings:\n    retention: {}\n",
		"unknown history key": "  settings:\n    run_history:\n      count: 5\n",
		"scalar settings":     "  settings: yes\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode([]byte(blueprintWithSettings(settings))); err == nil {
				t.Fatal("Decode accepted malformed run history settings")
			}
		})
	}
}

func TestDecodeRejectsMergedAndEncodedMalformedSettings(t *testing.T) {
	for name, settings := range map[string]string{
		"merged float limit":         "  settings:\n    run_history:\n      <<: {limit: 1.5}\n",
		"merged null values":         "  settings:\n    run_history:\n      <<: {limit: null, max_age: null}\n",
		"merged null settings":       "  <<: {settings: null}\n",
		"merged null history":        "  settings:\n    <<: {run_history: null}\n",
		"binary limit key":           "  settings:\n    run_history:\n      !!binary bGltaXQ=: 1.5\n",
		"binary history key":         "  settings:\n    !!binary cnVuX2hpc3Rvcnk=: null\n",
		"null sibling float limit":   "  null: ignored\n  settings:\n    run_history:\n      limit: 1.5\n",
		"null sibling null settings": "  null: ignored\n  settings:\n",
		"null key in settings":       "  settings:\n    null: x\n    run_history:\n      limit: 1.5\n",
		"null key in history":        "  settings:\n    run_history:\n      null: x\n      limit: 1.5\n",
		"null key only in settings":  "  settings:\n    null: ignored\n",
		"int key only in settings":   "  settings:\n    1: ignored\n",
		"null key only in history":   "  settings:\n    run_history:\n      null: ignored\n      limit: 7\n",
		"int key only in history":    "  settings:\n    run_history:\n      1: ignored\n      limit: 7\n",
		"merged null key in history": "  settings:\n    run_history:\n      limit: 7\n      <<: {null: ignored}\n",
		"aliased string limit":       "  settings:\n    run_history:\n      limit: *id\n",
	} {
		t.Run(name, func(t *testing.T) {
			source := strings.Replace(minimalBlueprint, "  id: demo\n", "  id: &id demo\n", 1)
			source = strings.Replace(source, "  base:\n", settings+"  base:\n", 1)
			if _, err := Decode([]byte(source)); err == nil {
				t.Fatal("Decode accepted malformed settings")
			}
		})
	}
}

func TestDecodeAcceptsMergedAndAliasedValidSettings(t *testing.T) {
	literal, err := Decode([]byte(blueprintWithSettings("  settings:\n    run_history:\n      limit: 3\n      max_age: 2d\n")))
	if err != nil {
		t.Fatal(err)
	}
	want := literal.Environment.Settings.RunHistory
	for name, settings := range map[string]string{
		"merged history":    "  settings:\n    run_history:\n      <<: {limit: 3, max_age: 2d}\n",
		"merged settings":   "  settings:\n    <<: {run_history: {limit: 3, max_age: 2d}}\n",
		"environment merge": "  <<: {settings: {run_history: {limit: 3, max_age: 2d}}}\n",
		"binary keys":       "  settings:\n    !!binary cnVuX2hpc3Rvcnk=: {limit: 3, max_age: 2d}\n",
	} {
		t.Run(name, func(t *testing.T) {
			source, err := Decode([]byte(blueprintWithSettings(settings)))
			if err != nil {
				t.Fatal(err)
			}
			got := source.Environment.Settings.RunHistory
			if got.Limit == nil || want.Limit == nil || *got.Limit != *want.Limit || *got.MaxAge != *want.MaxAge {
				t.Fatalf("settings = %#v, want %#v", got, want)
			}
		})
	}
}

func TestDecodeKeepsMergeKeysAndAliasesWithoutSettings(t *testing.T) {
	source := strings.Replace(minimalBlueprint, "  id: demo\n", "  id: &id demo\n", 1)
	if _, err := Decode([]byte(source)); err != nil {
		t.Fatalf("alias without settings: %v", err)
	}
	merged := strings.Replace(minimalBlueprint, "environment:\n", "environment:\n  <<: {control_script: demo}\n", 1)
	if _, err := Decode([]byte(merged)); err != nil {
		t.Fatalf("merge without settings: %v", err)
	}
}

func TestDecodeAcceptsTypedRunHistorySettings(t *testing.T) {
	source, err := Decode([]byte(blueprintWithSettings("  settings:\n    run_history:\n      limit: 0\n      max_age: 1d12h\n")))
	if err != nil {
		t.Fatal(err)
	}
	history := source.Environment.Settings.RunHistory
	if history == nil || history.Limit == nil || *history.Limit != 0 || history.MaxAge == nil || *history.MaxAge != "1d12h" {
		t.Fatalf("run history syntax = %#v", history)
	}
}

func aliasedApplicationsBlueprint(aliases int) string {
	requirements := make([]string, 512)
	for index := range requirements {
		requirements[index] = fmt.Sprintf("pkg%d", index)
	}
	source := strings.Replace(minimalBlueprint, "    application:\n      packages:\n        python:\n          requirements: [demo-server]\n",
		"    application: &app\n      packages:\n        python:\n          requirements: ["+strings.Join(requirements, ", ")+"]\n", 1)
	var aliasesText strings.Builder
	for index := 0; index < aliases; index++ {
		fmt.Fprintf(&aliasesText, "    a%d: *app\n", index)
	}
	return strings.Replace(source, "      executables:\n        server:\n          source: python\n          binary: demo-server\n",
		"      executables:\n        server:\n          source: python\n          binary: demo-server\n"+aliasesText.String(), 1)
}

// TestDecodeAcceptsAliasedApplicationsWithoutSettings guards the base
// behavior: settings validation must not decode the whole document again, which
// would count alias expansion across all applications at once.
func TestDecodeAcceptsAliasedApplicationsWithoutSettings(t *testing.T) {
	if _, err := Decode([]byte(aliasedApplicationsBlueprint(200))); err != nil {
		t.Fatal(err)
	}
}

// withKeyAnchor defines a YAML anchor for a key name on the (syntax-only)
// blueprint version scalar, so later keys can be written as aliases.
func withKeyAnchor(source, anchor, name string) string {
	return strings.Replace(source, "  version: 0.1.0\n", "  version: &"+anchor+" "+name+"\n", 1)
}

func TestDecodeFollowsAliasedKeysInSettings(t *testing.T) {
	// "environment" and "settings" written through aliases still reach the
	// settings validation.
	aliasedEnvironment := withKeyAnchor(minimalBlueprint, "envkey", "environment")
	aliasedEnvironment = strings.Replace(aliasedEnvironment, "environment:\n", "*envkey :\n", 1)
	if _, err := Decode([]byte(aliasedEnvironment)); err != nil {
		t.Fatalf("aliased environment key without settings: %v", err)
	}
	withNull := strings.Replace(aliasedEnvironment, "  base:\n", "  settings:\n  base:\n", 1)
	if _, err := Decode([]byte(withNull)); err == nil || !strings.Contains(err.Error(), "environment.settings must be a mapping") {
		t.Fatalf("explicit null settings through aliased environment key: %v", err)
	}
	aliasedSettings := withKeyAnchor(minimalBlueprint, "setkey", "settings")
	aliasedSettings = strings.Replace(aliasedSettings, "  base:\n", "  *setkey :\n    run_history:\n      limit: 1.5\n  base:\n", 1)
	if _, err := Decode([]byte(aliasedSettings)); err == nil || !strings.Contains(err.Error(), "limit must be an integer") {
		t.Fatalf("malformed settings through aliased settings key: %v", err)
	}
}

func TestDecodeAcceptsAliasedKnownKey(t *testing.T) {
	source := withKeyAnchor(minimalBlueprint, "limitkey", "limit")
	source = strings.Replace(source, "  base:\n", "  settings:\n    run_history:\n      *limitkey : 7\n  base:\n", 1)
	got, err := Decode([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	if got.Environment.Settings == nil || got.Environment.Settings.RunHistory == nil ||
		got.Environment.Settings.RunHistory.Limit == nil || *got.Environment.Settings.RunHistory.Limit != 7 {
		t.Fatalf("settings = %#v", got.Environment.Settings)
	}
}

func TestDecodeValidatesTaggedKeysTheTypedDecodeResolves(t *testing.T) {
	taggedEnvironment := strings.Replace(minimalBlueprint, "environment:\n", "!custom environment:\n", 1)
	for name, source := range map[string]string{
		"tagged environment key with null settings":  strings.Replace(taggedEnvironment, "  base:\n", "  settings:\n  base:\n", 1),
		"tagged settings key with float limit":       strings.Replace(minimalBlueprint, "  base:\n", "  !custom settings:\n    run_history:\n      limit: 1.5\n  base:\n", 1),
		"merge tagged settings key with float limit": strings.Replace(minimalBlueprint, "  base:\n", "  !!merge settings:\n    run_history:\n      limit: 1.5\n  base:\n", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode([]byte(source)); err == nil {
				t.Fatal("Decode accepted malformed settings behind a tagged key")
			}
		})
	}
	valid := strings.Replace(minimalBlueprint, "  base:\n", "  settings:\n    run_history:\n      !custom limit: 3\n  base:\n", 1)
	got, err := Decode([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if got.Environment.Settings == nil || *got.Environment.Settings.RunHistory.Limit != 3 {
		t.Fatalf("settings = %#v", got.Environment.Settings)
	}
}

func TestDecodeRejectsCompositeKeysInMergeSourcesWithoutPanicking(t *testing.T) {
	for name, settings := range map[string]string{
		"literal merge source": "  settings:\n    <<: {[a, b]: 1}\n",
		"aliased merge source": "  settings:\n    run_history: &h {[a, b]: 1}\n    <<: *h\n",
		"history merge source": "  settings:\n    run_history:\n      <<: {[a, b]: 1}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode([]byte(blueprintWithSettings(settings))); err == nil {
				t.Fatal("Decode accepted a composite key")
			}
		})
	}
}

func TestDecodeRejectsNullTaggedSettingsGroups(t *testing.T) {
	for name, settings := range map[string]string{
		"settings":    "  settings: !!null {}\n",
		"run_history": "  settings:\n    run_history: !!null {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Decode([]byte(blueprintWithSettings(settings)))
			if err == nil || !strings.Contains(err.Error(), "must be a mapping") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestDecodeRequiresPlainMappingTagsForSettingsGroups(t *testing.T) {
	for name, settings := range map[string]string{
		"settings str":       "  settings: !!str {run_history: {limit: 7}}\n",
		"settings seq":       "  settings: !!seq {run_history: {limit: 7}}\n",
		"settings custom":    "  settings: !custom {run_history: {limit: 7}}\n",
		"run_history str":    "  settings:\n    run_history: !!str {limit: 7}\n",
		"run_history seq":    "  settings:\n    run_history: !!seq {limit: 7}\n",
		"run_history custom": "  settings:\n    run_history: !custom {limit: 7}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Decode([]byte(blueprintWithSettings(settings)))
			if err == nil || !strings.Contains(err.Error(), "must be a mapping") {
				t.Fatalf("error = %v", err)
			}
		})
	}
	got, err := Decode([]byte(blueprintWithSettings("  settings: !!map {run_history: !!map {limit: 7}}\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Environment.Settings == nil || *got.Environment.Settings.RunHistory.Limit != 7 {
		t.Fatalf("settings = %#v", got.Environment.Settings)
	}
}

func TestResolveNeverSeesRawSettingsNode(t *testing.T) {
	settings := "  # {{missing}} head\n  settings: # {{missing}} line\n    run_history:\n      limit: 7 # {{missing}} limit\n    # {{missing}} foot\n"
	source, err := Decode([]byte(blueprintWithSettings(settings)))
	if err != nil {
		t.Fatal(err)
	}
	if source.Environment.SettingsNode.Kind != 0 {
		t.Fatal("Decode returned the raw settings node")
	}
	document, err := Resolve(source)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := document.Environment.EffectiveRunHistory().Limit; got != 7 {
		t.Fatalf("limit = %d", got)
	}
}

func TestResolveDoesNotRecurseOnSkippedRecursiveAlias(t *testing.T) {
	// "limit" is overridden by the explicit key, so the recursive alias in the
	// merge source is skipped by merge precedence.
	settings := "  settings:\n    run_history:\n      limit: 7\n      <<: {limit: &loop [*loop]}\n"
	done := make(chan error, 1)
	go func() {
		source, err := Decode([]byte(blueprintWithSettings(settings)))
		if err == nil {
			_, err = Resolve(source)
		}
		done <- err
	}()
	select {
	case <-done:
		// Either input is rejected early or it resolves; it must return.
	case <-time.After(5 * time.Second):
		t.Fatal("Decode or Resolve did not return")
	}
}

func TestResolveReportsSettingsVariablePaths(t *testing.T) {
	source, err := Decode([]byte(blueprintWithSettings("  settings:\n    run_history:\n      max_age: \"{{ missing }}\"\n")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(source); err == nil || !strings.Contains(err.Error(), "environment.settings.run_history.max_age") {
		t.Fatalf("error = %v", err)
	}
	defined := strings.Replace(minimalBlueprint, "  id: demo\n", "  id: demo\n  vars:\n    age: 30d\n", 1)
	defined = strings.Replace(defined, "  base:\n", "  settings:\n    run_history:\n      max_age: \"{{ age }}\"\n  base:\n", 1)
	source, err = Decode([]byte(defined))
	if err != nil {
		t.Fatal(err)
	}
	document, err := Resolve(source)
	if err != nil {
		t.Fatal(err)
	}
	if got := document.Environment.EffectiveRunHistory().MaxAgeSeconds; got != 30*24*60*60 {
		t.Fatalf("max age = %d", got)
	}
	if *source.Environment.Settings.RunHistory.MaxAge != "{{ age }}" {
		t.Fatal("Resolve mutated the caller's settings")
	}
}
