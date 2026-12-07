package deploy

import (
	"testing"

	"github.com/omry/reploy/internal/canonical"
	"github.com/omry/reploy/internal/providers"
)

func testDeployRealizedOutput(component string, node providers.NodeID, name string, invocationPath string) providers.RealizedOutput {
	qualified := providers.QualifiedOutput{Component: component, Name: name}
	provenance := providers.CanonicalProviderData{
		Schema: "python-console-script-v1",
		Value:  canonical.Object{"distribution": "pytest", "entry_point": "_pytest.config:_console_main"},
	}
	return providers.RealizedOutput{
		SupplierComponent: component,
		SupplierNode:      node,
		Name:              name,
		Candidate:         providers.ExecutableCandidate{InvocationPath: invocationPath, Provenance: provenance},
		Evidence: providers.ExecutableEvidence{
			Schema: providers.ExecutableEvidenceSchemaV1, Output: qualified, InvocationPath: invocationPath,
			LinkChain: []providers.LinkEvidence{},
			Terminal: providers.FileEvidence{
				Schema: providers.FileEvidenceSchemaV1, Path: invocationPath, Kind: "regular",
				Mode: "0755", Size: "128", SHA256: buildLockTestDigest("8"),
			},
			Access: providers.PortableAccessEvidence{
				Schema: providers.PortableAccessSchemaV1, Profile: providers.PortableOutputAccessV1,
				Paths: []providers.AccessPathEvidence{{Path: invocationPath, Kind: "regular", Mode: "0755", Required: "other-read-execute"}},
			},
			Facts: provenance,
		},
	}
}

func TestDeployBoundariesAcceptDottedOutputBasenamesAndRejectUnsafeNames(t *testing.T) {
	lock := validBuildLock(t)
	demoOutput := testDeployRealizedOutput("base", "base", "demo.tool", "/usr/bin/demo.tool")
	pyTestOutput := testDeployRealizedOutput("base", "base", "py.test", "/usr/bin/py.test")
	pytestOutput := testDeployRealizedOutput("base", "base", "pytest", "/usr/bin/pytest")
	lock.Catalog = []providers.RealizedOutput{demoOutput, pyTestOutput, pytestOutput}
	lock.RuntimePolicy.Plans[0].Executables = []providers.QualifiedOutput{
		{Component: "base", Name: "demo.tool"},
		{Component: "base", Name: "py.test"},
		{Component: "base", Name: "pytest"},
	}

	encoded, err := EncodeBuildLockV1(lock, acceptBuildLockProfile)
	if err != nil {
		t.Fatalf("EncodeBuildLockV1 with dotted outputs: %v", err)
	}
	if _, err := DecodeBuildLockV1(encoded, acceptBuildLockProfile); err != nil {
		t.Fatalf("DecodeBuildLockV1 with dotted outputs: %v", err)
	}

	validation := PrefixValidationV1{
		Schema:        PrefixValidationSchemaV1,
		SubjectRootFS: lock.FinalImage.RootFSSubject,
		Profiles:      []providers.ValidationEvidence{},
		RuntimePolicy: buildLockTestDigest("9"),
		ExposedOutputs: []providers.ExecutableEvidence{
			demoOutput.Evidence, pyTestOutput.Evidence, pytestOutput.Evidence,
		},
	}
	if err := ValidatePrefixValidation(validation); err != nil {
		t.Fatalf("ValidatePrefixValidation with dotted outputs: %v", err)
	}

	if err := validateQualifiedOutput(providers.QualifiedOutput{Component: "base", Name: "py.test"}); err != nil {
		t.Fatalf("validateQualifiedOutput(\"py.test\"): %v", err)
	}
	if err := ValidateRuntimePolicyV1(lock.RuntimePolicy); err != nil {
		t.Fatalf("ValidateRuntimePolicyV1 with dotted outputs: %v", err)
	}

	unsafeNames := []string{
		"", ".", "..", ".hidden", "py.test.", "../escape", "dir/name", `dir\name`,
		"/usr/bin/pytest", "-flag", "bad name", "bad\x00name", "bad\nname", "CON", "NUL.exe",
	}
	for _, name := range unsafeNames {
		t.Run("reject/"+name, func(t *testing.T) {
			if err := validateQualifiedOutput(providers.QualifiedOutput{Component: "base", Name: name}); err == nil {
				t.Fatalf("validateQualifiedOutput accepted unsafe name %q", name)
			}
			badPolicy := validRuntimePolicy()
			badPolicy.Plans[0].Executables = []providers.QualifiedOutput{{Component: "app", Name: name}}
			if err := ValidateRuntimePolicyV1(badPolicy); err == nil {
				t.Fatalf("ValidateRuntimePolicyV1 accepted unsafe name %q", name)
			}
		})
	}

	// Internal identifiers (such as edge requirement IDs) must remain strict.
	if err := validatePythonNodeOwner("py.test"); err == nil {
		t.Fatal("validatePythonNodeOwner accepted dotted component identifier")
	}
}
