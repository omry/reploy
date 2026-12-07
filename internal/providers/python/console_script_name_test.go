package python

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/blueprint"
	providerapi "github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providerstore"
)

func TestPythonConsoleScriptBasenamesAcrossInspectionBundleAndMaterialization(t *testing.T) {
	dir := t.TempDir()
	writeTestWheel(t, dir, "pytest-9.2.0-py3-none-any.whl", "pytest", "9.2.0", map[string]string{
		"py.test": "_pytest.config:_console_main",
		"pytest":  "_pytest.config:_console_main",
	})
	writeTestWheel(t, dir, "demo_tool-1.0.0-py3-none-any.whl", "demo-tool", "1.0.0", map[string]string{
		"demo.tool": "demo.cli:main",
	})

	pkgPytest, err := CanonicalPackageRequestV1("pytest==9.2.0")
	if err != nil {
		t.Fatal(err)
	}
	pkgDemo, err := CanonicalPackageRequestV1("demo-tool==1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	plan, platform, upstream, catalog, selectedEvidence := preparedNodeTestPlan(t, "pytest==9.2.0")
	multiRequest, err := CanonicalProviderRequestV1(PythonProviderRequestV1{
		Component:    "application",
		Interpreter:  blueprint.CommandRequirement{Command: "python", Supplier: "base"},
		Requirements: []providerapi.CanonicalPackageRequest{pkgPytest, pkgDemo},
	})
	if err != nil {
		t.Fatal(err)
	}
	for index := range plan.Nodes {
		if plan.Nodes[index].ID == "python/application" {
			plan.Nodes[index].Request = multiRequest
			plan.Nodes[index].Requirements.ProviderData = providerapi.CanonicalProviderData{
				Schema: multiRequest.Schema, Value: multiRequest.Value,
			}
		}
	}

	resolver := WheelNodeResolver{
		PrepareWheels: func(context.Context, providerapi.ResolveInput, providerapi.ExecutableEvidence) (string, error) {
			return dir, nil
		},
		ResolveInterpreter: func(context.Context, providerapi.ExecutableRequirement, []providerapi.RealizedOutput, providerapi.RealizedImageV1, blueprint.Platform) (providerapi.ExecutableEvidence, error) {
			return selectedEvidence, nil
		},
	}
	resolveRequest := providerapi.ResolveNodeRequest{
		Plan: plan, NodeID: "python/application", EarlierCatalog: catalog, Platform: platform,
		SourceCandidates: []providerapi.ResolvedSourceInput{}, Upstream: upstream, ReusableArtifacts: []providerstore.StoreObjectRef{},
	}
	resolved, err := providerapi.ResolveProviderNode(context.Background(), resolveRequest, resolver, preparedTestSink{}, providerapi.ProviderOwnerValidators{
		Profile: ValidateRequirementProfileV1, Bundle: ValidateResolvedBundlePayloadV1,
	})
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := DecodeCanonicalBundleDataV1("application", resolved.Bundle.Payload.ProviderPayload)
	if err != nil {
		t.Fatal(err)
	}
	wantOutputs := []PythonConsoleScriptV1{
		{Name: "demo.tool", Distribution: "demo-tool", EntryPoint: "demo.cli:main", Path: "/opt/reploy/providers/python/application/bin/demo.tool"},
		{Name: "py.test", Distribution: "pytest", EntryPoint: "_pytest.config:_console_main", Path: "/opt/reploy/providers/python/application/bin/py.test"},
		{Name: "pytest", Distribution: "pytest", EntryPoint: "_pytest.config:_console_main", Path: "/opt/reploy/providers/python/application/bin/pytest"},
	}
	if !reflect.DeepEqual(decoded.Outputs, wantOutputs) {
		t.Fatalf("bundle outputs = %#v, want %#v", decoded.Outputs, wantOutputs)
	}
	gotResolvedNames := make([]string, len(resolved.Bundle.Payload.Outputs))
	for index, output := range resolved.Bundle.Payload.Outputs {
		gotResolvedNames[index] = output.Name
	}
	if !reflect.DeepEqual(gotResolvedNames, []string{"demo.tool", "py.test", "pytest"}) {
		t.Fatalf("resolved outputs = %#v", gotResolvedNames)
	}

	validated := preparedTestConsumerValidation()
	transaction, err := (ComponentProvider{}).Materialize(providerapi.MaterializeInput{
		Bundle: resolved.Bundle, Profile: resolved.Profile,
		AssemblyParent: resolved.Bundle.Payload.Upstream,
		Carrier:        validated.Carrier, EnvironmentLauncher: validated.EnvironmentLauncher,
		FinalImageConfig: validated.FinalImageConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := providerapi.ValidateMaterializationTransaction(transaction); err != nil {
		t.Fatal(err)
	}

	wantPathsByID := map[string]string{
		GeneratedOutputExecutableIDV1("demo.tool"): "/opt/reploy/providers/python/application/bin/demo.tool",
		GeneratedOutputExecutableIDV1("py.test"):   "/opt/reploy/providers/python/application/bin/py.test",
		"output_pytest":                            "/opt/reploy/providers/python/application/bin/pytest",
		"venv_python":                              "/opt/reploy/providers/python/application/bin/python",
	}
	if len(transaction.GeneratedExecutables) != len(wantPathsByID) {
		t.Fatalf("generated executables = %#v", transaction.GeneratedExecutables)
	}
	for _, declaration := range transaction.GeneratedExecutables {
		if err := blueprint.ValidateProviderIdentifier("generated executable ID", declaration.ID); err != nil {
			t.Fatalf("generated declaration ID %q violates provider identifier rule: %v", declaration.ID, err)
		}
		if wantPath, found := wantPathsByID[declaration.ID]; !found || declaration.Path != wantPath {
			t.Fatalf("generated declaration = %#v, want path %q", declaration, wantPath)
		}
	}

	// Verify the exact output paths appear in argv after --reploy-python-output.
	var argvOutputs []string
	inOutputs := false
	for _, arg := range transaction.Argv {
		if arg.Kind == providerapi.TypedArgumentLiteral && arg.Literal == pythonOutputValidationMarker {
			inOutputs = true
			continue
		}
		if arg.Kind == providerapi.TypedArgumentLiteral && arg.Literal == pythonWheelArgumentMarker {
			break
		}
		if inOutputs && arg.Kind == providerapi.TypedArgumentLiteral {
			argvOutputs = append(argvOutputs, arg.Literal)
		}
	}
	wantArgvOutputs := []string{
		"/opt/reploy/providers/python/application/bin/demo.tool",
		"/opt/reploy/providers/python/application/bin/py.test",
		"/opt/reploy/providers/python/application/bin/pytest",
	}
	if !reflect.DeepEqual(argvOutputs, wantArgvOutputs) {
		t.Fatalf("argv outputs = %#v, want %#v", argvOutputs, wantArgvOutputs)
	}
}

func TestGeneratedOutputExecutableIDV1IsInjectiveAndValidIdentifier(t *testing.T) {
	names := []string{
		"pytest",
		"py.test",
		"demo.tool",
		"pyoutput_70792e74657374",
		"2to3",
		"Tool.CLI",
		"venv_python",
	}
	seen := map[string]string{}
	for _, name := range names {
		id := GeneratedOutputExecutableIDV1(name)
		if id == pythonVenvExecutableID {
			t.Fatalf("GeneratedOutputExecutableIDV1(%q) collided with %q", name, pythonVenvExecutableID)
		}
		if err := blueprint.ValidateProviderIdentifier("generated executable ID", id); err != nil {
			t.Fatalf("GeneratedOutputExecutableIDV1(%q) = %q: %v", name, id, err)
		}
		if previous, exists := seen[id]; exists {
			t.Fatalf("GeneratedOutputExecutableIDV1(%q) and (%q) collided on %q", previous, name, id)
		}
		seen[id] = name
	}
	if got := GeneratedOutputExecutableIDV1("pytest"); got != "output_pytest" {
		t.Fatalf("GeneratedOutputExecutableIDV1(\"pytest\") = %q, want output_pytest", got)
	}
}

func TestPythonConsoleScriptValidationRejectsUnsafeNamesAndEscapePaths(t *testing.T) {
	baseBundle := PythonBundleV1{
		Interpreter: schemaTestInterpreterEvidence(),
		Script:      schemaTestMaterializationScript(),
		Wheels: []PythonWheelV1{{
			Distribution: "pytest", Version: "9.2.0", Tags: []string{"py3-none-any"},
			Artifact: providerstore.ArtifactDescriptor{LogicalPath: "wheels/pytest-9.2.0-py3-none-any.whl", Kind: "wheel", Size: "100", SHA256: schemaTestDigest("a")},
		}},
		Sources: []providerapi.ResolvedSourceInput{},
	}

	unsafeNames := []string{
		"",
		".",
		"..",
		".hidden",
		"py.test.",
		"../escape",
		"nested/script",
		`nested\script`,
		"/usr/bin/pytest",
		"-flag",
		"bad name",
		"bad\x00name",
		"bad\nname",
		"bad\x1bname",
		"CON",
		"NUL.exe",
	}
	for _, name := range unsafeNames {
		t.Run("bundle/"+name, func(t *testing.T) {
			candidate := baseBundle
			candidate.Outputs = []PythonConsoleScriptV1{{
				Name: name, Distribution: "pytest", EntryPoint: "_pytest.config:_console_main",
				Path: "/opt/reploy/providers/python/application/bin/" + name,
			}}
			if err := ValidateBundleV1("application", candidate); err == nil {
				t.Fatalf("ValidateBundleV1 accepted unsafe console script name %q", name)
			}
		})
	}

	// Valid dotted name with an escaped path must still be rejected.
	escaped := baseBundle
	escaped.Outputs = []PythonConsoleScriptV1{{
		Name: "py.test", Distribution: "pytest", EntryPoint: "_pytest.config:_console_main",
		Path: "/opt/reploy/providers/python/application/bin/../py.test",
	}}
	if err := ValidateBundleV1("application", escaped); err == nil || !strings.Contains(err.Error(), "component venv") {
		t.Fatalf("escaped dotted path error = %v", err)
	}

	// Wheel inspection itself accepts pytest's exact pair and generic dotted names,
	// and rejects traversal/separators/control/NUL/empty entries.
	filename := "pytest-9.2.0-py3-none-any.whl"
	validWheel := testInspectionWheel(t, filename, "pytest", "9.2.0", "Metadata-Version: 2.1\nName: pytest\nVersion: 9.2.0\n", "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n", "[console_scripts]\npy.test = _pytest.config:_console_main\npytest = _pytest.config:_console_main\ndemo.tool = _pytest.config:_console_main\n")
	inspected, err := InspectWheelReaderV1(context.Background(), bytes.NewReader(validWheel), int64(len(validWheel)), filename, testInspectionDescriptor(validWheel, filename))
	if err != nil {
		t.Fatal(err)
	}
	wantScripts := []WheelConsoleScriptV1{
		{Name: "demo.tool", Target: "_pytest.config:_console_main"},
		{Name: "py.test", Target: "_pytest.config:_console_main"},
		{Name: "pytest", Target: "_pytest.config:_console_main"},
	}
	if !reflect.DeepEqual(inspected.ConsoleScripts, wantScripts) {
		t.Fatalf("inspected scripts = %#v, want %#v", inspected.ConsoleScripts, wantScripts)
	}
	for _, entry := range []string{"", ".", "..", "../escape", "/usr/bin/bad", "a/b", `a\b`, "a\x00b", "a\x07b"} {
		badWheel := testInspectionWheel(t, filename, "pytest", "9.2.0", "Metadata-Version: 2.1\nName: pytest\nVersion: 9.2.0\n", "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n", "[console_scripts]\n"+entry+" = _pytest.config:_console_main\n")
		if _, err := InspectWheelReaderV1(context.Background(), bytes.NewReader(badWheel), int64(len(badWheel)), filename, testInspectionDescriptor(badWheel, filename)); err == nil {
			t.Fatalf("InspectWheelReaderV1 accepted unsafe console script %q", entry)
		}
	}
}
