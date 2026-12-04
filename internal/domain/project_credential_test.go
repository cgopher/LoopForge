package domain

import (
	"fmt"
	"testing"
)

func TestProjectCredentialCustomAcceptsManyVariables(t *testing.T) {
	fields := make([]ProjectCredentialVariableInput, 0, 40)
	for i := 0; i < 40; i++ {
		fields = append(fields, ProjectCredentialVariableInput{Name: fmt.Sprintf("CUSTOM_VAR_%d", i)})
	}
	input := ProjectCredentialInput{Name: "自定义", Kind: ProjectCredentialCustom, Fields: fields}
	if err := input.Validate(); err != nil {
		t.Fatalf("custom credential with %d variables rejected: %v", len(fields), err)
	}
}

func TestProjectCredentialCustomRequiresAtLeastOneVariable(t *testing.T) {
	input := ProjectCredentialInput{Name: "自定义", Kind: ProjectCredentialCustom}
	if err := input.Validate(); err == nil {
		t.Fatal("custom credential without variables was accepted")
	}
}
