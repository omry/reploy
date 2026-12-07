package blueprint

import (
	"fmt"
	"regexp"
	"strings"
)

var portableNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var providerIdentifierPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
var pythonDistributionNamePattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?$`)

const DefaultControlScriptName = "appctl"

var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

func resolveNames(environment EnvironmentSyntax) (string, string, error) {
	id := strings.TrimSpace(environment.ID)
	if err := validatePortableName("environment.id", id); err != nil {
		return "", "", err
	}
	controlScript := strings.TrimSpace(environment.ControlScript)
	if controlScript == "" {
		controlScript = DefaultControlScriptName
	}
	if err := validatePortableName("environment.control_script", controlScript); err != nil {
		return "", "", err
	}
	return id, controlScript, nil
}

func validatePortableName(field string, name string) error {
	if !portableNamePattern.MatchString(name) || strings.HasSuffix(name, ".") {
		return fmt.Errorf("%s %q must be a portable basename using letters, numbers, '.', '_', or '-'", field, name)
	}
	stem, _, _ := strings.Cut(name, ".")
	if windowsReservedNames[strings.ToUpper(stem)] {
		return fmt.Errorf("%s must not use platform-reserved filename %q", field, name)
	}
	return nil
}

// ValidateEnvironmentID applies the portable environment identifier grammar
// at staging-only sidecar boundaries outside this package.
func ValidateEnvironmentID(field string, name string) error {
	return validatePortableName(field, name)
}

// ValidateExecutableOutputName validates a provider-supplied executable output
// basename (such as a Python console-script filename) using the portable
// basename grammar while keeping component, option, and internal identifier
// rules restricted to ValidateProviderIdentifier.
func ValidateExecutableOutputName(field string, name string) error {
	return validatePortableName(field, name)
}

func validateProviderIdentifier(field string, name string) error {
	if !providerIdentifierPattern.MatchString(name) {
		return fmt.Errorf("%s must match [a-z][a-z0-9_-]*", field)
	}
	return nil
}

// ValidateProviderIdentifier applies the shared component, option, and internal
// identifier grammar at command and overlay boundaries outside this package.
func ValidateProviderIdentifier(field string, name string) error {
	return validateProviderIdentifier(field, name)
}

// ValidatePythonDistributionName applies the Python project-name grammar used
// by staging package overrides and provider-owned package identities.
func ValidatePythonDistributionName(field string, name string) error {
	if !pythonDistributionNamePattern.MatchString(name) {
		return fmt.Errorf("%s must be a valid Python distribution name using letters, numbers, '.', '_', or '-'", field)
	}
	return nil
}

func validateNonBaseComponentIdentifier(field string, name string) error {
	if err := validateProviderIdentifier(field, name); err != nil {
		return err
	}
	if name == "base" {
		return fmt.Errorf("%s uses reserved root component name %q", field, name)
	}
	return nil
}
