package kubernetes

import (
	"encoding/json"
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
)

// SetDynamicModuleStopped moves the module named name between a live policy's
// spec and the annotation that keeps a stopped module. It changes nothing else
// in the policy, and reports whether it changed anything. The policy stays
// even when nothing else is in it: without it, the domain's extensions would
// start to apply to the route.
func SetDynamicModuleStopped(policy *unstructured.Unstructured, name string, stopped bool) (changed bool, err error) {
	if stopped {
		return stopDynamicModule(policy, name)
	}
	return allowDynamicModule(policy, name)
}

func stopDynamicModule(policy *unstructured.Unstructured, name string) (bool, error) {
	entries, _, err := unstructured.NestedSlice(policy.Object, "spec", "dynamicModule")
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(entries, func(e interface{}) bool { return moduleName(e) == name })
	if i < 0 {
		return false, nil
	}
	entry, err := json.Marshal(entries[i])
	if err != nil {
		return false, err
	}
	annotations := policy.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[StoppedDynamicModuleAnnotation] = string(entry)
	policy.SetAnnotations(annotations)
	return true, setDynamicModules(policy, slices.Delete(entries, i, i+1))
}

func allowDynamicModule(policy *unstructured.Unstructured, name string) (bool, error) {
	annotations := policy.GetAnnotations()
	stored, ok := annotations[StoppedDynamicModuleAnnotation]
	if !ok {
		return false, nil
	}
	var entry map[string]interface{}
	if err := utiljson.Unmarshal([]byte(stored), &entry); err != nil {
		return false, fmt.Errorf("read annotation %s: %w", StoppedDynamicModuleAnnotation, err)
	}
	if moduleName(entry) != name {
		return false, nil
	}
	entries, _, err := unstructured.NestedSlice(policy.Object, "spec", "dynamicModule")
	if err != nil {
		return false, err
	}
	delete(annotations, StoppedDynamicModuleAnnotation)
	if len(annotations) == 0 {
		annotations = nil // removes the field
	}
	policy.SetAnnotations(annotations)
	return true, setDynamicModules(policy, append(entries, entry))
}

func setDynamicModules(policy *unstructured.Unstructured, entries []interface{}) error {
	if len(entries) == 0 {
		unstructured.RemoveNestedField(policy.Object, "spec", "dynamicModule")
		return nil
	}
	return unstructured.SetNestedSlice(policy.Object, entries, "spec", "dynamicModule")
}

func moduleName(entry interface{}) string {
	m, _ := entry.(map[string]interface{})
	name, _ := m["name"].(string)
	return name
}
