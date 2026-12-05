package workflow

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestValidateAcceptsAcyclicWorkflow(t *testing.T) {
	def := Definition{Tasks: []Task{
		{ID: "ship", Name: "Ship", ScriptVersionID: "a0000000-0000-4000-8000-000000000001", DependsOn: []string{"build"}},
		{ID: "lint", Name: "Lint", ScriptVersionID: "a0000000-0000-4000-8000-000000000002"},
		{ID: "build", Name: "Build", ScriptVersionID: "a0000000-0000-4000-8000-000000000003", DependsOn: []string{"lint"}},
	}}
	if issues := Validate(def); len(issues) != 0 {
		t.Fatalf("expected valid definition, got %#v", issues)
	}
	order, err := TopologicalOrder(def)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"lint", "build", "ship"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %#v, want %#v", order, want)
	}
}

func TestResolveInputsFromWorkflowAndDependencyOutputs(t *testing.T) {
	task := Task{Inputs: map[string]json.RawMessage{
		"literal": json.RawMessage(`42`),
		"name":    json.RawMessage(`{"$ref":{"scope":"workflow","path":"customer.name"}}`),
		"count":   json.RawMessage(`{"$ref":{"scope":"task","task":"extract","path":"summary.count"}}`),
	}}
	inputs := map[string]json.RawMessage{"customer": json.RawMessage(`{"name":"Ada"}`)}
	outputs := map[string]json.RawMessage{"extract": json.RawMessage(`{"summary":{"count":3}}`)}
	got, err := ResolveInputs(task, inputs, outputs)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["literal"] != float64(42) || decoded["name"] != "Ada" || decoded["count"] != float64(3) {
		t.Fatalf("resolved inputs = %#v", decoded)
	}
}

func TestEvaluateConditionUsesSuccessfulDependencyOutputSnapshot(t *testing.T) {
	outputs := map[string]json.RawMessage{"build": json.RawMessage(`{"meta":{"ready":true},"count":1}`)}
	tests := []struct {
		name      string
		condition Condition
		want      bool
	}{
		{"equals", Condition{Ref: Reference{Scope: "task", Task: "build", Path: "meta.ready"}, Operator: "equals", Value: json.RawMessage(`true`)}, true},
		{"not equals", Condition{Ref: Reference{Scope: "task", Task: "build", Path: "count"}, Operator: "not_equals", Value: json.RawMessage(`2`)}, true},
		{"numeric equivalence", Condition{Ref: Reference{Scope: "task", Task: "build", Path: "count"}, Operator: "equals", Value: json.RawMessage(`1.0`)}, true},
		{"exists", Condition{Ref: Reference{Scope: "task", Task: "build", Path: "meta.ready"}, Operator: "exists"}, true},
		{"missing negative comparison", Condition{Ref: Reference{Scope: "task", Task: "build", Path: "missing"}, Operator: "not_equals", Value: json.RawMessage(`2`)}, false},
		{"missing exists", Condition{Ref: Reference{Scope: "task", Task: "build", Path: "missing"}, Operator: "exists"}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := EvaluateCondition(test.condition, outputs)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("EvaluateCondition() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestEvaluateConditionUsesStructuralJSONEquality(t *testing.T) {
	condition := Condition{
		Ref:      Reference{Scope: "task", Task: "source", Path: "value"},
		Operator: "equals", Value: json.RawMessage(`{"a":[1,true],"b":"x"}`),
	}
	got, err := EvaluateCondition(condition, map[string]json.RawMessage{"source": json.RawMessage(`{"value":{"b":"x","a":[1.0,true]}}`)})
	if err != nil || !got {
		t.Fatalf("structural comparison = %v, %v; want true, nil", got, err)
	}
}

func TestEvaluateConditionRejectsExcessiveNumberExponent(t *testing.T) {
	condition := Condition{
		Ref:      Reference{Scope: "task", Task: "source", Path: "value"},
		Operator: "equals", Value: json.RawMessage(`1e999999999`),
	}
	_, err := EvaluateCondition(condition, map[string]json.RawMessage{"source": json.RawMessage(`{"value":1}`)})
	if err == nil || !strings.Contains(err.Error(), "exponent exceeds the comparison limit") {
		t.Fatalf("excessive exponent comparison error = %v, want bounded exponent error", err)
	}
}

func TestValidateRequiresTaskInputReferenceDependency(t *testing.T) {
	def := Definition{Tasks: []Task{
		{ID: "upstream", Name: "Upstream", ScriptVersionID: "v1"},
		{ID: "downstream", Name: "Downstream", ScriptVersionID: "v2", Inputs: map[string]json.RawMessage{
			"value": json.RawMessage(`{"$ref":{"scope":"task","task":"upstream","path":"value"}}`),
		}},
	}}
	issues := Validate(def)
	if len(issues) == 0 || issues[0].Field != "inputs.value" {
		t.Fatalf("expected missing dependency validation issue, got %#v", issues)
	}
}

func TestValidateConditionRequiresDeclaredDependencyOutput(t *testing.T) {
	valid := Definition{Tasks: []Task{
		{ID: "source", Name: "Source", ScriptVersionID: "v1"},
		{ID: "next", Name: "Next", ScriptVersionID: "v2", DependsOn: []string{"source"}, Condition: &Condition{
			Ref: Reference{Scope: "task", Task: "source", Path: "result.ready"}, Operator: "equals", Value: json.RawMessage(`true`),
		}},
	}}
	if issues := Validate(valid); len(issues) != 0 {
		t.Fatalf("valid condition rejected: %#v", issues)
	}

	invalid := []Task{
		{ID: "root", Name: "Root", ScriptVersionID: "v1", Condition: &Condition{Ref: Reference{Scope: "task", Task: "other", Path: "ok"}, Operator: "exists"}},
		{ID: "other", Name: "Other", ScriptVersionID: "v2"},
	}
	issues := Validate(Definition{Tasks: invalid})
	if len(issues) == 0 {
		t.Fatal("accepted condition on a root task")
	}

	invalid = []Task{
		{ID: "source", Name: "Source", ScriptVersionID: "v1"},
		{ID: "next", Name: "Next", ScriptVersionID: "v2", Condition: &Condition{Ref: Reference{Scope: "task", Task: "source", Path: "ok"}, Operator: "exists"}},
	}
	issues = Validate(Definition{Tasks: invalid})
	if len(issues) == 0 {
		t.Fatal("accepted condition referencing undeclared dependency")
	}
}

func TestValidateConditionRejectsInvalidOperatorValueAndPath(t *testing.T) {
	base := Condition{Ref: Reference{Scope: "task", Task: "source", Path: "result.value"}, Operator: "equals", Value: json.RawMessage(`1`)}
	invalid := []Condition{
		{Ref: base.Ref, Operator: "exec", Value: json.RawMessage(`1`)},
		{Ref: base.Ref, Operator: "equals"},
		{Ref: base.Ref, Operator: "equals", Value: json.RawMessage(`{`)},
		{Ref: base.Ref, Operator: "exists", Value: json.RawMessage(`null`)},
		{Ref: Reference{Scope: "workflow", Path: "x"}, Operator: "exists"},
		{Ref: Reference{Scope: "task", Task: "source", Path: strings.Repeat("a.", maxReferencePathSegments)}, Operator: "exists"},
	}
	for _, condition := range invalid {
		if err := ValidateCondition(condition); err == nil {
			t.Errorf("accepted invalid condition %#v", condition)
		}
	}
}

func TestValidateValuesEnforcesDeclaredTypeAndRequiredFields(t *testing.T) {
	schema := json.RawMessage(`{"required":["count"],"count":{"type":"integer"},"label":{"type":"string"}}`)
	if err := ValidateValues(json.RawMessage(`{"count":3,"label":"ok"}`), schema); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{`{}`, `{"count":"3"}`, `{"count":3,"other":true}`} {
		if err := ValidateValues(json.RawMessage(value), schema); err == nil {
			t.Fatalf("accepted invalid input object %s", value)
		}
	}
}

func TestValidateValuesRecursesIntoObjectAndArraySchemas(t *testing.T) {
	schema := json.RawMessage(`{"record":{"type":"object","required":["id"],"properties":{"id":{"type":"integer"}}},"labels":{"type":"array","items":{"type":"string"}}}`)
	if err := ValidateValues(json.RawMessage(`{"record":{"id":4},"labels":["ready"]}`), schema); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		`{"record":{"id":"wrong"},"labels":["ready"]}`,
		`{"record":{},"labels":["ready"]}`,
		`{"record":{"id":4},"labels":[4]}`,
	} {
		if err := ValidateValues(json.RawMessage(value), schema); err == nil {
			t.Fatalf("accepted invalid nested value %s", value)
		}
	}
}

func TestTopologicalOrderIsDeterministicForParallelTasks(t *testing.T) {
	def := Definition{Tasks: []Task{
		{ID: "z", Name: "Z", ScriptVersionID: "a0000000-0000-4000-8000-000000000001"},
		{ID: "a", Name: "A", ScriptVersionID: "a0000000-0000-4000-8000-000000000002"},
		{ID: "m", Name: "M", ScriptVersionID: "a0000000-0000-4000-8000-000000000003"},
	}}
	for i := 0; i < 10; i++ {
		order, err := TopologicalOrder(def)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"a", "m", "z"}; !reflect.DeepEqual(order, want) {
			t.Fatalf("order = %#v, want %#v", order, want)
		}
	}
}

func TestValidateRejectsMissingReferences(t *testing.T) {
	def := Definition{Tasks: []Task{
		{ID: "one", Name: "One", ScriptVersionID: "a0000000-0000-4000-8000-000000000001", DependsOn: []string{"missing"}},
	}}
	issues := Validate(def)
	if len(issues) != 1 || issues[0].Field != "depends_on" {
		t.Fatalf("unexpected issues: %#v", issues)
	}
}

func TestValidateRejectsCycles(t *testing.T) {
	def := Definition{Tasks: []Task{
		{ID: "one", Name: "One", ScriptVersionID: "a0000000-0000-4000-8000-000000000001", DependsOn: []string{"two"}},
		{ID: "two", Name: "Two", ScriptVersionID: "a0000000-0000-4000-8000-000000000002", DependsOn: []string{"one"}},
	}}
	issues := Validate(def)
	if len(issues) != 1 || issues[0].Message != "dependency graph contains a cycle" {
		t.Fatalf("unexpected issues: %#v", issues)
	}
}

func TestValidateRejectsDuplicateIDsAndDependencies(t *testing.T) {
	def := Definition{Tasks: []Task{
		{ID: "same", Name: "First", ScriptVersionID: "v1"},
		{ID: "same", Name: "Second", ScriptVersionID: "v2"},
		{ID: "child", Name: "Child", ScriptVersionID: "v3", DependsOn: []string{"same", "same"}},
	}}
	issues := Validate(def)
	if len(issues) != 2 {
		t.Fatalf("got %#v, want two uniqueness issues", issues)
	}
}

func TestValidateRejectsTaskLimit(t *testing.T) {
	def := Definition{Tasks: make([]Task, MaxTasks+1)}
	if issues := Validate(def); len(issues) == 0 {
		t.Fatal("expected task-count issue")
	}
}

func TestValidateTaskSecretBindings(t *testing.T) {
	base := Definition{Tasks: []Task{{ID: "task", Name: "Task", ScriptVersionID: "version", Secrets: map[string]SecretBinding{
		"API_TOKEN": {ConnectionID: "a0000000-0000-4000-8000-000000000001", SecretName: "API_TOKEN"},
	}}}}
	if issues := Validate(base); len(issues) != 0 {
		t.Fatalf("valid secret binding rejected: %#v", issues)
	}
	for _, tc := range []struct {
		name    string
		envName string
		binding SecretBinding
	}{
		{"bad environment", "bad-name", SecretBinding{ConnectionID: "a0000000-0000-4000-8000-000000000001", SecretName: "API_TOKEN"}},
		{"bad secret name", "API_TOKEN", SecretBinding{ConnectionID: "a0000000-0000-4000-8000-000000000001", SecretName: "token"}},
	} {
		def := Definition{Tasks: []Task{{ID: "task", Name: "Task", ScriptVersionID: "version", Secrets: map[string]SecretBinding{tc.envName: tc.binding}}}}
		issues := Validate(def)
		if len(issues) == 0 {
			t.Fatalf("accepted %s binding", tc.name)
		}
	}
	tooMany := make(map[string]SecretBinding)
	for i := 0; i < 33; i++ {
		tooMany[fmt.Sprintf("SECRET_%02d", i)] = SecretBinding{ConnectionID: "a0000000-0000-4000-8000-000000000001", SecretName: "API_TOKEN"}
	}
	if issues := Validate(Definition{Tasks: []Task{{ID: "task", Name: "Task", ScriptVersionID: "version", Secrets: tooMany}}}); len(issues) == 0 {
		t.Fatal("accepted more than 32 secret bindings")
	}
}
