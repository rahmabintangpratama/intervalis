package workflow

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
)

const maxReferencePathBytes = 1024
const maxReferencePathSegments = 32
const maxConditionValueBytes = 64 * 1024
const maxComparedJSONNumberBytes = 4096
const maxComparedJSONNumberExponent = 10000

// Reference is a data dependency embedded in one task input mapping. Paths use
// dot-separated object keys; array indexing is intentionally not implicit.
type Reference struct {
	Scope string `json:"scope"`
	Task  string `json:"task,omitempty"`
	Path  string `json:"path"`
}

// ParseReference recognizes the reserved {"$ref":{...}} mapping form.
func ParseReference(raw json.RawMessage) (Reference, bool, error) {
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil || len(value) != 1 {
		return Reference{}, false, nil
	}
	refJSON, exists := value["$ref"]
	if !exists {
		return Reference{}, false, nil
	}
	var ref Reference
	if err := json.Unmarshal(refJSON, &ref); err != nil || ref.Path == "" {
		return Reference{}, true, fmt.Errorf("reference must include a non-empty path")
	}
	if len(ref.Path) > maxReferencePathBytes {
		return Reference{}, true, fmt.Errorf("reference path exceeds %d bytes", maxReferencePathBytes)
	}
	parts := strings.Split(ref.Path, ".")
	if len(parts) > maxReferencePathSegments {
		return Reference{}, true, fmt.Errorf("reference path exceeds %d segments", maxReferencePathSegments)
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" || part == "$ref" {
			return Reference{}, true, fmt.Errorf("reference path contains an invalid segment")
		}
	}
	switch ref.Scope {
	case "workflow":
		if ref.Task != "" {
			return Reference{}, true, fmt.Errorf("workflow reference cannot name a task")
		}
	case "task":
		if ref.Task == "" {
			return Reference{}, true, fmt.Errorf("task reference must name a task")
		}
	default:
		return Reference{}, true, fmt.Errorf("reference scope must be workflow or task")
	}
	return ref, true, nil
}

// ValidateCondition checks the bounded condition data contract. Conditions can
// inspect task outputs only; workflow values and executable expressions are
// intentionally unsupported.
func ValidateCondition(condition Condition) error {
	if condition.Ref.Scope != "task" || condition.Ref.Task == "" {
		return fmt.Errorf("reference must name a task output")
	}
	if condition.Ref.Path == "" || len(condition.Ref.Path) > maxReferencePathBytes {
		return fmt.Errorf("reference path must be non-empty and at most %d bytes", maxReferencePathBytes)
	}
	parts := strings.Split(condition.Ref.Path, ".")
	if len(parts) > maxReferencePathSegments {
		return fmt.Errorf("reference path exceeds %d segments", maxReferencePathSegments)
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" || part == "$ref" {
			return fmt.Errorf("reference path contains an invalid segment")
		}
	}
	switch condition.Operator {
	case "exists":
		if len(condition.Value) != 0 {
			return fmt.Errorf("exists condition cannot include a value")
		}
	case "equals", "not_equals":
		if len(condition.Value) == 0 || len(condition.Value) > maxConditionValueBytes || !json.Valid(condition.Value) {
			return fmt.Errorf("condition value must be valid JSON no larger than %d bytes", maxConditionValueBytes)
		}
		if err := validateJSONDepth(condition.Value, 32); err != nil {
			return fmt.Errorf("condition value %w", err)
		}
	default:
		return fmt.Errorf("operator must be equals, not_equals, or exists")
	}
	return nil
}

func validateJSONDepth(raw json.RawMessage, maximum int) error {
	depth := 0
	inString, escaped := false, false
	for _, character := range raw {
		if inString {
			if escaped {
				escaped = false
			} else if character == '\\' {
				escaped = true
			} else if character == '"' {
				inString = false
			}
			continue
		}
		switch character {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > maximum {
				return fmt.Errorf("exceeds %d nested levels", maximum)
			}
		case '}', ']':
			depth--
		}
	}
	return nil
}

// EvaluateCondition evaluates a condition against successful task output
// snapshots. Missing paths produce false for all operators, including
// not_equals, so absence cannot accidentally satisfy a negative comparison.
func EvaluateCondition(condition Condition, taskOutputs map[string]json.RawMessage) (bool, error) {
	if err := ValidateCondition(condition); err != nil {
		return false, err
	}
	var root map[string]json.RawMessage
	if raw := taskOutputs[condition.Ref.Task]; len(raw) == 0 || json.Unmarshal(raw, &root) != nil || root == nil {
		return false, nil
	}
	actual := rawObjectPath(root, condition.Ref.Path)
	if condition.Operator == "exists" {
		return len(actual) != 0, nil
	}
	if len(actual) == 0 {
		return false, nil
	}
	var left, right any
	if err := decodeJSONValue(actual, &left); err != nil {
		return false, fmt.Errorf("task output at %q is invalid JSON: %w", condition.Ref.Path, err)
	}
	if err := decodeJSONValue(condition.Value, &right); err != nil {
		return false, fmt.Errorf("condition value is invalid JSON: %w", err)
	}
	equal, err := jsonValuesEqual(left, right)
	if err != nil {
		return false, err
	}
	if condition.Operator == "not_equals" {
		return !equal, nil
	}
	return equal, nil
}

func decodeJSONValue(raw json.RawMessage, target *any) error {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	return decoder.Decode(target)
}

func jsonValuesEqual(left, right any) (bool, error) {
	switch l := left.(type) {
	case json.Number:
		r, ok := right.(json.Number)
		if !ok {
			return false, nil
		}
		lr, err := boundedJSONRational(l)
		if err != nil {
			return false, err
		}
		rr, err := boundedJSONRational(r)
		if err != nil {
			return false, err
		}
		return lr.Cmp(rr) == 0, nil
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok || len(l) != len(r) {
			return false, nil
		}
		for key, value := range l {
			other, exists := r[key]
			if !exists {
				return false, nil
			}
			equal, err := jsonValuesEqual(value, other)
			if err != nil || !equal {
				return equal, err
			}
		}
		return true, nil
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false, nil
		}
		for i := range l {
			equal, err := jsonValuesEqual(l[i], r[i])
			if err != nil || !equal {
				return equal, err
			}
		}
		return true, nil
	default:
		return reflect.DeepEqual(left, right), nil
	}
}

// boundedJSONRational limits both input precision and exponent before Rat
// builds powers of ten. JSON permits exponents large enough to exhaust memory
// when expanded into an exact rational, even when the encoded number is short.
func boundedJSONRational(value json.Number) (*big.Rat, error) {
	text := string(value)
	if len(text) > maxComparedJSONNumberBytes {
		return nil, fmt.Errorf("JSON number exceeds the %d-byte comparison limit", maxComparedJSONNumberBytes)
	}
	if exponentAt := strings.IndexAny(text, "eE"); exponentAt >= 0 {
		exponentText := text[exponentAt+1:]
		exponent, err := strconv.ParseInt(exponentText, 10, 64)
		if err != nil || exponent < -maxComparedJSONNumberExponent || exponent > maxComparedJSONNumberExponent {
			return nil, fmt.Errorf("JSON number exponent exceeds the comparison limit of ±%d", maxComparedJSONNumberExponent)
		}
	}
	rational, ok := new(big.Rat).SetString(text)
	if !ok {
		return nil, fmt.Errorf("invalid JSON number for comparison")
	}
	return rational, nil
}

// ResolveInputs materializes one task's declared input mappings. Literal JSON
// values are copied unchanged; references read only the supplied workflow
// inputs and successful dependency outputs.
func ResolveInputs(task Task, workflowInputs map[string]json.RawMessage, taskOutputs map[string]json.RawMessage) (json.RawMessage, error) {
	resolved := make(map[string]json.RawMessage, len(task.Inputs))
	for key, raw := range task.Inputs {
		ref, isRef, err := ParseReference(raw)
		if err != nil {
			return nil, fmt.Errorf("input %q: %w", key, err)
		}
		if !isRef {
			resolved[key] = append(json.RawMessage(nil), raw...)
			continue
		}
		var source json.RawMessage
		switch ref.Scope {
		case "workflow":
			source = objectPath(workflowInputs, ref.Path)
		case "task":
			var object map[string]json.RawMessage
			if err := json.Unmarshal(taskOutputs[ref.Task], &object); err == nil {
				source = rawObjectPath(object, ref.Path)
			}
		}
		if len(source) == 0 {
			return nil, fmt.Errorf("input %q references unavailable value %s", key, referencePath(ref))
		}
		resolved[key] = append(json.RawMessage(nil), source...)
	}
	encoded, err := json.Marshal(resolved)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

// ValidateWorkflowReferences ensures every workflow-scoped input reference
// resolves before a run is created, including references used by later tasks.
func ValidateWorkflowReferences(def Definition, workflowInputs map[string]json.RawMessage) []Issue {
	issues := make([]Issue, 0)
	for _, task := range def.Tasks {
		for name, raw := range task.Inputs {
			ref, isRef, err := ParseReference(raw)
			if err != nil || !isRef || ref.Scope != "workflow" {
				continue
			}
			if len(objectPath(workflowInputs, ref.Path)) == 0 {
				issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: fmt.Sprintf("workflow input %q is missing", ref.Path)})
			}
		}
	}
	return issues
}

func objectPath(root map[string]json.RawMessage, path string) json.RawMessage {
	parts := strings.Split(path, ".")
	value := root[parts[0]]
	return nestedPath(value, parts[1:])
}

func rawObjectPath(root map[string]json.RawMessage, path string) json.RawMessage {
	parts := strings.Split(path, ".")
	value := root[parts[0]]
	return nestedPath(value, parts[1:])
}

func nestedPath(value json.RawMessage, parts []string) json.RawMessage {
	for _, part := range parts {
		var object map[string]json.RawMessage
		if json.Unmarshal(value, &object) != nil {
			return nil
		}
		value = object[part]
		if len(value) == 0 {
			return nil
		}
	}
	if !json.Valid(value) {
		return nil
	}
	return value
}

func referencePath(ref Reference) string {
	if ref.Scope == "task" {
		return "tasks." + ref.Task + "." + ref.Path
	}
	return "workflow." + ref.Path
}

// ValidateValues checks an object against the product's deliberately small
// JSON type contract. Supported property types are object, array, string,
// number, integer, boolean, and null.
func ValidateValues(valuesJSON, schemaJSON json.RawMessage) error {
	values := make(map[string]json.RawMessage)
	if err := json.Unmarshal(valuesJSON, &values); err != nil || values == nil {
		return fmt.Errorf("values must be a JSON object")
	}
	var schemaDoc struct {
		Required []string `json:"required"`
	}
	_ = json.Unmarshal(schemaJSON, &schemaDoc)
	schema := make(map[string]json.RawMessage)
	if len(schemaJSON) == 0 {
		schemaJSON = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil || schema == nil {
		return fmt.Errorf("schema must be a JSON object")
	}
	if err := ValidateSchema(schemaJSON); err != nil {
		return err
	}
	delete(schema, "required")
	for key, raw := range values {
		property, exists := schema[key]
		if !exists {
			return fmt.Errorf("value %q is not declared", key)
		}
		if err := validateValueDepth(raw, property, key, 0); err != nil {
			return err
		}
	}
	for _, key := range schemaDoc.Required {
		if _, exists := values[key]; !exists {
			return fmt.Errorf("required value %q is missing", key)
		}
	}
	return nil
}

// ValidateSchema checks object-property schemas supported by task I/O.
func ValidateSchema(schemaJSON json.RawMessage) error {
	return validateSchemaDepth(schemaJSON, 0)
}

func validateSchemaDepth(schemaJSON json.RawMessage, depth int) error {
	if depth > 32 {
		return fmt.Errorf("schema nesting exceeds 32 levels")
	}
	schema := decodeSchema(schemaJSON)
	var document map[string]json.RawMessage
	if err := json.Unmarshal(schemaJSON, &document); err != nil || document == nil {
		return fmt.Errorf("schema must be a JSON object")
	}
	if rawRequired, exists := document["required"]; exists {
		var required []string
		if err := json.Unmarshal(rawRequired, &required); err != nil {
			return fmt.Errorf("schema required must be a string array")
		}
		for _, key := range required {
			if _, exists := schema[key]; !exists {
				return fmt.Errorf("required schema property %q is not declared", key)
			}
		}
	}
	for name, raw := range schema {
		if err := validateDescriptor(raw, depth+1); err != nil {
			return fmt.Errorf("schema for %q: %w", name, err)
		}
	}
	return nil
}

func validateDescriptor(raw json.RawMessage, depth int) error {
	if depth > 32 {
		return fmt.Errorf("schema nesting exceeds 32 levels")
	}
	var descriptor struct {
		Type       string                     `json:"type"`
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
		Items      json.RawMessage            `json:"items"`
	}
	if err := json.Unmarshal(raw, &descriptor); err != nil || descriptor.Type == "" {
		return fmt.Errorf("must declare a type")
	}
	switch descriptor.Type {
	case "object", "array", "string", "number", "integer", "boolean", "null":
	default:
		return fmt.Errorf("has an unsupported type")
	}
	if descriptor.Type == "object" {
		if len(descriptor.Items) > 0 {
			return fmt.Errorf("object schema cannot declare items")
		}
		encoded, _ := json.Marshal(map[string]any{"required": descriptor.Required})
		var requiredOnly map[string]json.RawMessage
		_ = json.Unmarshal(encoded, &requiredOnly)
		for key, property := range descriptor.Properties {
			requiredOnly[key] = property
		}
		encoded, _ = json.Marshal(requiredOnly)
		if err := validateSchemaDepth(encoded, depth+1); err != nil {
			return err
		}
	} else if descriptor.Type == "array" {
		if len(descriptor.Properties) > 0 || len(descriptor.Required) > 0 {
			return fmt.Errorf("array schema cannot declare properties or required")
		}
		if len(descriptor.Items) == 0 {
			return fmt.Errorf("array schema must declare items")
		}
		if err := validateDescriptor(descriptor.Items, depth+1); err != nil {
			return fmt.Errorf("array item schema: %w", err)
		}
	} else if len(descriptor.Properties) > 0 || len(descriptor.Items) > 0 || len(descriptor.Required) > 0 {
		return fmt.Errorf("properties, required, and items are only valid for object or array types")
	}
	return nil
}

func validateValueDepth(raw, schema json.RawMessage, path string, depth int) error {
	if depth > 32 {
		return fmt.Errorf("value %q exceeds 32 nested levels", path)
	}
	var descriptor struct {
		Type       string                     `json:"type"`
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
		Items      json.RawMessage            `json:"items"`
	}
	if err := json.Unmarshal(schema, &descriptor); err != nil || descriptor.Type == "" {
		return fmt.Errorf("schema for %q is invalid", path)
	}
	if !matchesType(raw, descriptor.Type) {
		return fmt.Errorf("value %q must have type %s", path, descriptor.Type)
	}
	switch descriptor.Type {
	case "object":
		properties, _ := json.Marshal(descriptor.Properties)
		var nested map[string]json.RawMessage
		_ = json.Unmarshal(properties, &nested)
		if nested == nil {
			nested = map[string]json.RawMessage{}
		}
		required, _ := json.Marshal(descriptor.Required)
		nested["required"] = required
		if err := validateValuesDepth(raw, mustJSON(nested), depth+1); err != nil {
			return fmt.Errorf("value %q: %w", path, err)
		}
	case "array":
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return fmt.Errorf("value %q must be an array", path)
		}
		for index, item := range items {
			if err := validateValueDepth(item, descriptor.Items, fmt.Sprintf("%s[%d]", path, index), depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateValuesDepth(valuesJSON, schemaJSON json.RawMessage, depth int) error {
	if depth > 32 {
		return fmt.Errorf("nested values exceed 32 levels")
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(valuesJSON, &values); err != nil || values == nil {
		return fmt.Errorf("values must be a JSON object")
	}
	var schemaDoc struct {
		Required []string `json:"required"`
	}
	_ = json.Unmarshal(schemaJSON, &schemaDoc)
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(schemaJSON, &schema); err != nil || schema == nil {
		return fmt.Errorf("schema must be a JSON object")
	}
	delete(schema, "required")
	for key, raw := range values {
		property, exists := schema[key]
		if !exists {
			return fmt.Errorf("value %q is not declared", key)
		}
		if err := validateValueDepth(raw, property, key, depth); err != nil {
			return err
		}
	}
	for _, key := range schemaDoc.Required {
		if _, exists := values[key]; !exists {
			return fmt.Errorf("required value %q is missing", key)
		}
	}
	return nil
}

func mustJSON(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

// ValidateBindings checks that each task input targets a declared script
// parameter and that task-output references name a declared dependency output.
func ValidateBindings(def Definition, parameters, outputs map[string]json.RawMessage) []Issue {
	byID := make(map[string]Task, len(def.Tasks))
	for _, task := range def.Tasks {
		byID[task.ID] = task
	}
	issues := make([]Issue, 0)
	for _, task := range def.Tasks {
		parameterSchema := decodeSchema(parameters[task.ScriptVersionID])
		var declaredParameters map[string]json.RawMessage
		_ = json.Unmarshal(parameters[task.ScriptVersionID], &declaredParameters)
		var required []string
		_ = json.Unmarshal(declaredParameters["required"], &required)
		for _, name := range required {
			if _, mapped := task.Inputs[name]; !mapped {
				issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: "required script parameter is not mapped"})
			}
		}
		for name, raw := range task.Inputs {
			descriptor, exists := parameterSchema[name]
			if !exists {
				issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: "does not match a declared script parameter"})
				continue
			}
			ref, isRef, err := ParseReference(raw)
			if err != nil {
				continue
			} // Validate reports the parse error.
			if !json.Valid(raw) {
				issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: "must contain valid JSON"})
				continue
			}
			if !isRef {
				var typeInfo struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(descriptor, &typeInfo)
				if typeInfo.Type != "" && !matchesType(raw, typeInfo.Type) {
					issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: "literal value does not match script parameter type " + typeInfo.Type})
				}
				continue
			}
			if ref.Scope == "task" {
				source, exists := byID[ref.Task]
				if !exists {
					continue
				}
				outputDescriptor, pathExists := schemaPath(decodeSchema(outputs[source.ScriptVersionID]), ref.Path)
				if !pathExists {
					issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: fmt.Sprintf("task %q output path %q is not declared", ref.Task, ref.Path)})
					continue
				}
				var sourceType, targetType struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(outputDescriptor, &sourceType)
				_ = json.Unmarshal(descriptor, &targetType)
				if sourceType.Type != "" && targetType.Type != "" && sourceType.Type != targetType.Type {
					issues = append(issues, Issue{TaskID: task.ID, Field: "inputs." + name, Message: fmt.Sprintf("task %q output type %s does not match parameter type %s", ref.Task, sourceType.Type, targetType.Type)})
				}
			}
		}
	}
	return issues
}

func decodeSchema(raw json.RawMessage) map[string]json.RawMessage {
	var schema map[string]json.RawMessage
	_ = json.Unmarshal(raw, &schema)
	if schema == nil {
		return map[string]json.RawMessage{}
	}
	delete(schema, "required")
	return schema
}

func schemaPathExists(schema map[string]json.RawMessage, path string) bool {
	_, exists := schemaPath(schema, path)
	return exists
}

func schemaPath(schema map[string]json.RawMessage, path string) (json.RawMessage, bool) {
	parts := strings.Split(path, ".")
	for i, part := range parts {
		descriptor, exists := schema[part]
		if !exists {
			return nil, false
		}
		if i == len(parts)-1 {
			return descriptor, true
		}
		var nested struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(descriptor, &nested) != nil || nested.Properties == nil {
			return nil, false
		}
		schema = nested.Properties
	}
	return nil, false
}

func matchesType(raw json.RawMessage, want string) bool {
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return false
	}
	switch want {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "number":
		n, ok := value.(json.Number)
		if !ok {
			return false
		}
		f, err := strconv.ParseFloat(string(n), 64)
		return err == nil && !math.IsInf(f, 0) && !math.IsNaN(f)
	case "integer":
		n, ok := value.(json.Number)
		if !ok {
			return false
		}
		_, err := strconv.ParseInt(string(n), 10, 64)
		return err == nil
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	default:
		return false
	}
}
