package workflow

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const MaxTasks = 100

// Definition is the immutable graph payload stored with a workflow version.
type Definition struct {
	Tasks []Task `json:"tasks"`
}

type Task struct {
	ID              string                     `json:"id"`
	Name            string                     `json:"name"`
	ScriptVersionID string                     `json:"script_version_id"`
	DependsOn       []string                   `json:"depends_on,omitempty"`
	Inputs          map[string]json.RawMessage `json:"inputs,omitempty"`
	Condition       *Condition                 `json:"condition,omitempty"`
	Secrets         map[string]SecretBinding   `json:"secrets,omitempty"`
}

// Condition is evaluated after every dependency succeeds and before task inputs
// are resolved or an execution attempt is created. Value is used only by the
// equality operators; Exists ignores it.
type Condition struct {
	Ref      Reference       `json:"ref"`
	Operator string          `json:"operator"`
	Value    json.RawMessage `json:"value,omitempty"`
}

// SecretBinding maps one task environment variable name to a workspace secret.
// The secret value is never part of a workflow definition.
type SecretBinding struct {
	ConnectionID string `json:"connection_id"`
	SecretName   string `json:"secret_name"`
}

type Issue struct {
	TaskID  string `json:"task_id,omitempty"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (i Issue) Error() string {
	if i.TaskID == "" {
		return fmt.Sprintf("%s: %s", i.Field, i.Message)
	}
	return fmt.Sprintf("task %q %s: %s", i.TaskID, i.Field, i.Message)
}

// Validate checks graph structure without consulting persistence. Published script references
// are checked by the store in the same transaction that publishes the workflow version.
func Validate(def Definition) []Issue {
	return validate(def, true)
}

func validate(def Definition, checkCycles bool) []Issue {
	issues := make([]Issue, 0)
	if len(def.Tasks) == 0 {
		return []Issue{{Field: "tasks", Message: "must contain at least one task"}}
	}
	if len(def.Tasks) > MaxTasks {
		issues = append(issues, Issue{Field: "tasks", Message: fmt.Sprintf("cannot contain more than %d tasks", MaxTasks)})
	}

	byID := make(map[string]Task, len(def.Tasks))
	for _, task := range def.Tasks {
		if task.ID == "" {
			issues = append(issues, Issue{TaskID: task.ID, Field: "id", Message: "is required"})
			continue
		}
		if _, exists := byID[task.ID]; exists {
			issues = append(issues, Issue{TaskID: task.ID, Field: "id", Message: "must be unique"})
			continue
		}
		byID[task.ID] = task
		if task.Name == "" {
			issues = append(issues, Issue{TaskID: task.ID, Field: "name", Message: "is required"})
		}
		if task.ScriptVersionID == "" {
			issues = append(issues, Issue{TaskID: task.ID, Field: "script_version_id", Message: "is required"})
		}
	}

	for _, task := range def.Tasks {
		seen := make(map[string]struct{}, len(task.DependsOn))
		for _, dependency := range task.DependsOn {
			if dependency == task.ID {
				issues = append(issues, Issue{TaskID: task.ID, Field: "depends_on", Message: "cannot depend on itself"})
				continue
			}
			if _, exists := byID[dependency]; !exists {
				issues = append(issues, Issue{TaskID: task.ID, Field: "depends_on", Message: fmt.Sprintf("references unknown task %q", dependency)})
				continue
			}
			if _, duplicate := seen[dependency]; duplicate {
				issues = append(issues, Issue{TaskID: task.ID, Field: "depends_on", Message: fmt.Sprintf("contains duplicate task %q", dependency)})
				continue
			}
			seen[dependency] = struct{}{}
		}
		for name, raw := range task.Inputs {
			if strings.TrimSpace(name) == "" {
				issues = append(issues, Issue{TaskID: task.ID, Field: "inputs", Message: "input names cannot be empty"})
			}
			if !json.Valid(raw) {
				issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: "must contain valid JSON"})
				continue
			}
			ref, isRef, err := ParseReference(raw)
			if err != nil {
				issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: err.Error()})
				continue
			}
			if isRef && ref.Scope == "task" {
				if _, declared := seen[ref.Task]; !declared {
					issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: fmt.Sprintf("task reference %q must also be declared in depends_on", ref.Task)})
				}
			}
		}
		if task.Condition != nil {
			field := "condition"
			if len(task.DependsOn) == 0 {
				issues = append(issues, Issue{TaskID: task.ID, Field: field, Message: "requires at least one dependency"})
			}
			if task.Condition.Ref.Scope != "task" {
				issues = append(issues, Issue{TaskID: task.ID, Field: field + ".ref", Message: "must reference a task output"})
			} else if _, declared := seen[task.Condition.Ref.Task]; !declared {
				issues = append(issues, Issue{TaskID: task.ID, Field: field + ".ref", Message: fmt.Sprintf("task reference %q must also be declared in depends_on", task.Condition.Ref.Task)})
			}
			if err := ValidateCondition(*task.Condition); err != nil {
				issues = append(issues, Issue{TaskID: task.ID, Field: field, Message: err.Error()})
			}
		}
		if len(task.Secrets) > 32 {
			issues = append(issues, Issue{TaskID: task.ID, Field: "secrets", Message: "cannot contain more than 32 bindings"})
		}
		for envName, binding := range task.Secrets {
			if !ValidEnvironmentName(envName) {
				issues = append(issues, Issue{TaskID: task.ID, Field: "secrets." + envName, Message: "environment variable name must use uppercase letters, digits, and underscores and start with a letter or underscore"})
			}
			if strings.TrimSpace(binding.ConnectionID) == "" {
				issues = append(issues, Issue{TaskID: task.ID, Field: "secrets." + envName + ".connection_id", Message: "is required"})
			}
			if !validSecretName(binding.SecretName) {
				issues = append(issues, Issue{TaskID: task.ID, Field: "secrets." + envName + ".secret_name", Message: "must use an uppercase secret name"})
			}
		}
	}

	if checkCycles && len(issues) == 0 {
		if _, err := TopologicalOrder(def); err != nil {
			issues = append(issues, Issue{Field: "tasks", Message: "dependency graph contains a cycle"})
		}
	}
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].TaskID != issues[j].TaskID {
			return issues[i].TaskID < issues[j].TaskID
		}
		if issues[i].Field != issues[j].Field {
			return issues[i].Field < issues[j].Field
		}
		return issues[i].Message < issues[j].Message
	})
	return issues
}

func ValidEnvironmentName(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for i, r := range value {
		if r == '_' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

func validSecretName(value string) bool {
	if len(value) == 0 || len(value) > 128 || value[0] < 'A' || value[0] > 'Z' {
		return false
	}
	for _, r := range value[1:] {
		if r != '_' && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// TopologicalOrder returns a stable order among simultaneously runnable tasks.
func TopologicalOrder(def Definition) ([]string, error) {
	if issues := validate(def, false); len(issues) != 0 {
		return nil, issues[0]
	}
	dependents := make(map[string][]string, len(def.Tasks))
	indegree := make(map[string]int, len(def.Tasks))
	for _, task := range def.Tasks {
		indegree[task.ID] = len(task.DependsOn)
		for _, dependency := range task.DependsOn {
			dependents[dependency] = append(dependents[dependency], task.ID)
		}
	}
	ready := make([]string, 0, len(def.Tasks))
	for id, degree := range indegree {
		if degree == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	order := make([]string, 0, len(def.Tasks))
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)
		for _, dependent := range dependents[id] {
			indegree[dependent]--
			if indegree[dependent] == 0 {
				ready = append(ready, dependent)
				sort.Strings(ready)
			}
		}
	}
	if len(order) != len(def.Tasks) {
		return nil, fmt.Errorf("dependency graph contains a cycle")
	}
	return order, nil
}
