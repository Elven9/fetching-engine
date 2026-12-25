package profile

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// selectorList is a Reader selector option: one CSS selector or a list of them.
type selectorList []string

var selectorListType = reflect.TypeFor[selectorList]()

// notAllowed lists keys that are known but never allowed, by raw type, with the reason. They get
// a specific message instead of "unknown key".
var notAllowed = map[reflect.Type]map[string]string{
	reflect.TypeFor[rawReader](): {
		"viewport":            "the Reader viewport is never configurable",
		"inject_page_script":  "injected scripts are never allowed",
		"inject_frame_script": "injected scripts are never allowed",
		"injectPageScript":    "injected scripts are never allowed",
		"injectFrameScript":   "injected scripts are never allowed",
		"instruction":         "LLM options are never allowed",
		"json_schema":         "LLM options are never allowed",
		"jsonSchema":          "LLM options are never allowed",
		"with_generated_alt":  "LLM options are never allowed",
		"withGeneratedAlt":    "LLM options are never allowed",
	},
}

// decodeNode decodes n into v strictly: unknown and duplicate keys fail, and every error names
// the offending path. Scalar values are never echoed in errors, so secrets can't leak.
// Supported kinds: pointer, struct (fields tagged yaml:"key"), map[string]T, []string,
// selectorList, string and int. A null node leaves v unchanged.
func decodeNode(n *yaml.Node, v reflect.Value, path string) error {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		return decodeNode(n, v.Elem(), path)
	case reflect.Struct:
		return decodeStruct(n, v, path)
	case reflect.Map:
		return decodeMap(n, v, path)
	case reflect.Slice:
		return decodeList(n, v, path)
	case reflect.String:
		if n.Kind != yaml.ScalarNode {
			return fmt.Errorf("%s: expected a string", path)
		}
		v.SetString(n.Value)
		return nil
	case reflect.Int:
		if n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
			return fmt.Errorf("%s: expected an integer", path)
		}
		i, err := strconv.ParseInt(strings.ReplaceAll(n.Value, "_", ""), 0, 64)
		if err != nil {
			return fmt.Errorf("%s: invalid integer", path)
		}
		v.SetInt(i)
		return nil
	}
	return fmt.Errorf("%s: unsupported type %s", path, v.Type())
}

func decodeStruct(n *yaml.Node, v reflect.Value, path string) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: expected a mapping", orRoot(path))
	}
	t := v.Type()
	fields := make(map[string]int, t.NumField())
	for i := range t.NumField() {
		if tag := t.Field(i).Tag.Get("yaml"); tag != "" {
			fields[tag] = i
		}
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, err := mappingKey(n.Content[i], path, seen)
		if err != nil {
			return err
		}
		p := join(path, key)
		idx, ok := fields[key]
		if !ok {
			if why, bad := notAllowed[t][key]; bad {
				return fmt.Errorf("%s: not allowed: %s", p, why)
			}
			return fmt.Errorf("%s: unknown key", p)
		}
		if err := decodeNode(n.Content[i+1], v.Field(idx), p); err != nil {
			return err
		}
	}
	return nil
}

func decodeMap(n *yaml.Node, v reflect.Value, path string) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: expected a mapping", path)
	}
	if v.Type().Key().Kind() != reflect.String {
		return fmt.Errorf("%s: unsupported map key type", path)
	}
	if v.IsNil() {
		v.Set(reflect.MakeMap(v.Type()))
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, err := mappingKey(n.Content[i], path, seen)
		if err != nil {
			return err
		}
		elem := reflect.New(v.Type().Elem()).Elem()
		if err := decodeNode(n.Content[i+1], elem, join(path, key)); err != nil {
			return err
		}
		v.SetMapIndex(reflect.ValueOf(key).Convert(v.Type().Key()), elem)
	}
	return nil
}

func decodeList(n *yaml.Node, v reflect.Value, path string) error {
	if v.Type().Elem().Kind() != reflect.String {
		return fmt.Errorf("%s: unsupported list type", path)
	}
	if n.Kind == yaml.ScalarNode && v.Type() == selectorListType {
		v.Set(reflect.ValueOf(selectorList{n.Value}))
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		return fmt.Errorf("%s: expected a list", path)
	}
	out := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
	for i, item := range n.Content {
		if err := decodeNode(item, out.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
			return err
		}
	}
	v.Set(out)
	return nil
}

func mappingKey(k *yaml.Node, path string, seen map[string]bool) (string, error) {
	for k.Kind == yaml.AliasNode {
		k = k.Alias
	}
	if k.Kind != yaml.ScalarNode {
		return "", fmt.Errorf("%s: mapping keys must be strings", orRoot(path))
	}
	if seen[k.Value] {
		return "", fmt.Errorf("%s: duplicate key", join(path, k.Value))
	}
	seen[k.Value] = true
	return k.Value, nil
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func orRoot(path string) string {
	if path == "" {
		return "(root)"
	}
	return path
}
