package workflow

import (
	"reflect"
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
