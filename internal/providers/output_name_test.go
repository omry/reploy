package providers

import (
	"testing"

	"github.com/omry/reploy/internal/blueprint"
)

func TestOutputBoundariesAcceptDottedBasenamesAndRejectUnsafeNames(t *testing.T) {
	validNames := []string{"demo.tool", "py.test", "pytest"}
	unsafeNames := []string{
		"", ".", "..", ".hidden", "py.test.", "../escape", "dir/name", `dir\name`,
		"/usr/bin/pytest", "-flag", "bad name", "bad\x00name", "bad\nname", "CON", "NUL.exe",
	}

	for _, name := range validNames {
		t.Run("accept/"+name, func(t *testing.T) {
			// Plan OutputDeclaration
			declaration := OutputDeclaration{
				SupplierComponent: "base", Name: name, Kind: OutputKindExecutable,
				CandidatePath: "/usr/bin/" + name, Provenance: providerData("base-export-v1"),
			}
			if err := ValidateNodeSpec(basePlanNode(declaration)); err != nil {
				t.Fatalf("ValidateNodeSpec(%q): %v", name, err)
			}

			// ResolvedBundle
			payload := validPythonBundlePayload()
			payload.Outputs[0].Name = name
			payload.Outputs[0].Candidate.InvocationPath = "/opt/reploy/python/application/bin/" + name
			bundle, err := NewResolvedBundle(payload, acceptTestBundleOwner)
			if err != nil {
				t.Fatalf("NewResolvedBundle(%q): %v", name, err)
			}
			if err := ValidateResolvedBundle(bundle, acceptTestBundleOwner); err != nil {
				t.Fatalf("ValidateResolvedBundle(%q): %v", name, err)
			}

			// RealizedOutput & Final ExecutableEvidence & ValidateRealizedBundleOutputs
			realized := catalogOutput("python/application", "application", name, "/opt/reploy/python/application/bin/"+name)
			realized.Candidate.Provenance = payload.Outputs[0].Candidate.Provenance
			if err := ValidateRealizedOutput(realized); err != nil {
				t.Fatalf("ValidateRealizedOutput(%q): %v", name, err)
			}
			if err := ValidateFinalExecutableEvidence(realized.Evidence); err != nil {
				t.Fatalf("ValidateFinalExecutableEvidence(%q): %v", name, err)
			}
			if err := ValidateRealizedBundleOutputs(bundle, []RealizedOutput{realized}); err != nil {
				t.Fatalf("ValidateRealizedBundleOutputs(%q): %v", name, err)
			}
		})
	}

	for _, name := range unsafeNames {
		t.Run("reject/"+name, func(t *testing.T) {
			declaration := OutputDeclaration{
				SupplierComponent: "base", Name: name, Kind: OutputKindExecutable,
				CandidatePath: "/usr/bin/safe", Provenance: providerData("base-export-v1"),
			}
			if err := ValidateNodeSpec(basePlanNode(declaration)); err == nil {
				t.Fatalf("ValidateNodeSpec accepted unsafe output name %q", name)
			}

			payload := validPythonBundlePayload()
			payload.Outputs[0].Name = name
			if err := ValidateResolvedBundlePayload(payload, acceptTestBundleOwner); err == nil {
				t.Fatalf("ValidateResolvedBundlePayload accepted unsafe output name %q", name)
			}

			realized := catalogOutput("python/application", "application", name, "/opt/reploy/python/application/bin/safe")
			if err := ValidateRealizedOutput(realized); err == nil {
				t.Fatalf("ValidateRealizedOutput accepted unsafe output name %q", name)
			}
			if err := ValidateFinalExecutableEvidence(realized.Evidence); err == nil {
				t.Fatalf("ValidateFinalExecutableEvidence accepted unsafe output name %q", name)
			}
		})
	}

	// Internal identifiers must still reject dotted names.
	if err := ValidateGeneratedExecutableDeclaration(GeneratedExecutableDeclaration{
		ID: "output_py.test", Path: "/opt/reploy/providers/python/application/bin/py.test",
		ExclusiveRoot: "/opt/reploy/providers/python/application", ValidationPolicy: ValidationPolicyCompatible,
	}); err == nil {
		t.Fatal("ValidateGeneratedExecutableDeclaration accepted dotted internal ID")
	}
	if err := blueprint.ValidateProviderIdentifier("requirement ID", "py.test"); err == nil {
		t.Fatal("ValidateProviderIdentifier accepted dotted internal ID")
	}
}
