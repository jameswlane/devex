package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tailscale/hujson"
)

// isJSONCPath reports whether path names a JSON-with-comments file, which
// DevEx edits in place so the user's comments and trailing commas survive.
func isJSONCPath(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".jsonc")
}

// parseJSONCObject parses a JSONC (JSON with comments and trailing commas)
// document. It returns the comment-preserving AST along with the semantic
// object model the rest of the planner merges against.
func parseJSONCObject(data []byte, path string) (hujson.Value, *jsonObject, error) {
	// hujson requires a newline after a final line comment; JSONC does not.
	if !bytes.HasSuffix(data, []byte("\n")) {
		data = append(bytes.Clone(data), '\n')
	}
	ast, err := hujson.Parse(data)
	if err != nil {
		return hujson.Value{}, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	// Standardize rewrites comment bytes in place, and a Clone can still share
	// them with ast, so standardize a separately parsed copy.
	standard, err := hujson.Standardize(bytes.Clone(data))
	if err != nil {
		return hujson.Value{}, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	doc, err := ParseJSONObject(standard, path)
	if err != nil {
		return hujson.Value{}, nil, err
	}
	return ast, doc, nil
}

type jsonPatchOp struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value,omitempty"`
}

// patchJSONC applies the semantic difference between orig and updated to the
// JSONC AST, so members DevEx did not change keep their comments. Objects are
// diffed per key; arrays use explicit kept-index mappings when provided in
// arrayKept (so equal elements keep the right comments) and greedy matching
// otherwise. If an edit touches a duplicated key in orig, or removes or
// replaces a value that contains one, patchJSONC fails clearly without modifying the document.
func patchJSONC(ast hujson.Value, path, before string, orig, updated *jsonObject, arrayKept map[string][]int) (string, error) {
	var ops []jsonPatchOp
	diffJSONObjects("", orig, updated, arrayKept, &ops)
	if len(ops) == 0 {
		return before, nil
	}
	for _, op := range ops {
		for _, dup := range orig.DuplicateKeys {
			if isPathAtOrBelow(op.Path, dup) || op.Op != "add" && isPathAtOrBelow(dup, op.Path) {
				return "", duplicateKeyError(path, dup)
			}
		}
	}
	patch, err := json.Marshal(ops)
	if err != nil {
		return "", fmt.Errorf("encode JSONC patch: %w", err)
	}
	patched, err := hujson.Parse([]byte(ast.String()))
	if err != nil {
		return "", fmt.Errorf("copy JSONC document: %w", err)
	}
	if err := patched.Patch(patch); err != nil {
		return "", fmt.Errorf("apply JSONC patch: %w", err)
	}
	patched.Format()
	out := reindentTabs(string(patched.Pack()), detectIndent(ast))
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, nil
}

func diffJSONObjects(prefix string, orig, updated *jsonObject, arrayKept map[string][]int, ops *[]jsonPatchOp) {
	for _, e := range orig.Entries {
		if _, ok := updated.Get(e.Key); !ok {
			*ops = append(*ops, jsonPatchOp{Op: "remove", Path: prefix + "/" + escapeJSONPointer(e.Key)})
		}
	}
	for _, e := range updated.Entries {
		path := prefix + "/" + escapeJSONPointer(e.Key)
		old, ok := orig.Get(e.Key)
		if !ok {
			*ops = append(*ops, jsonPatchOp{Op: "add", Path: path, Value: marshalJSONValue(e.Value)})
			continue
		}
		oldObj, oldIsObj := old.(*jsonObject)
		newObj, newIsObj := e.Value.(*jsonObject)
		if oldIsObj && newIsObj {
			diffJSONObjects(path, oldObj, newObj, arrayKept, ops)
			continue
		}
		oldArr, oldIsArr := old.(*jsonArray)
		newArr, newIsArr := e.Value.(*jsonArray)
		if oldIsArr && newIsArr {
			diffJSONArrays(path, oldArr, newArr, arrayKept[path], ops)
			continue
		}
		if !jsonSemanticEqual(old, e.Value) {
			*ops = append(*ops, jsonPatchOp{Op: "replace", Path: path, Value: marshalJSONValue(e.Value)})
		}
	}
}

// diffJSONArrays keeps the elements of orig that survive in updated so their
// comments remain intact, removes the rest, and inserts new elements at their
// target positions. When keptOrigIdx is non-nil (length == len(updated.Items)),
// keptOrigIdx[k] >= 0 identifies the exact index in orig kept at position k.
func diffJSONArrays(path string, orig, updated *jsonArray, keptOrigIdx []int, ops *[]jsonPatchOp) {
	keptOrig := make([]bool, len(orig.Items))
	keptNew := make([]bool, len(updated.Items))
	if len(keptOrigIdx) == len(updated.Items) {
		for k, origIdx := range keptOrigIdx {
			if origIdx >= 0 && origIdx < len(orig.Items) {
				keptOrig[origIdx] = true
				keptNew[k] = true
			}
		}
	} else {
		next := 0
		for i, item := range orig.Items {
			for k := next; k < len(updated.Items); k++ {
				if jsonSemanticEqual(item, updated.Items[k]) {
					keptOrig[i], keptNew[k] = true, true
					next = k + 1
					break
				}
			}
		}
	}
	for i := len(orig.Items) - 1; i >= 0; i-- {
		if !keptOrig[i] {
			*ops = append(*ops, jsonPatchOp{Op: "remove", Path: fmt.Sprintf("%s/%d", path, i)})
		}
	}
	for k, item := range updated.Items {
		if !keptNew[k] {
			*ops = append(*ops, jsonPatchOp{Op: "add", Path: fmt.Sprintf("%s/%d", path, k), Value: marshalJSONValue(item)})
		}
	}
}

// jsoncPermissionsCommented returns a boolean per element of the effective
// (last) top-level "permissions" array in ast indicating whether that element
// carries any JSONC comment.
func jsoncPermissionsCommented(ast *hujson.Value) []bool {
	if ast == nil {
		return nil
	}
	obj, ok := ast.Value.(*hujson.Object)
	if !ok {
		return nil
	}
	var permsArr *hujson.Array
	for i := range obj.Members {
		m := &obj.Members[i]
		if name, isLit := m.Name.Value.(hujson.Literal); !isLit || name.String() != "permissions" {
			continue
		}
		if arr, isArr := m.Value.Value.(*hujson.Array); isArr {
			permsArr = arr
		}
	}
	if permsArr == nil {
		return nil
	}
	// A comment after an element's comma is stored with the next element (or the
	// array's end), but on the same line it belongs to the element before it.
	// When it reaches the next element's line, it could belong to either.
	out := make([]bool, len(permsArr.Elements))
	for i := range permsArr.Elements {
		elem := permsArr.Elements[i]
		sameLine, rest, nextLine := bytes.Cut(elem.BeforeExtra, []byte("\n"))
		if i > 0 {
			out[i-1] = out[i-1] || hujsonExtraHasComment(sameLine)
			stillOpen := bytes.LastIndex(sameLine, []byte("/*")) > bytes.LastIndex(sameLine, []byte("*/"))
			if nextLine && !stillOpen {
				elem.BeforeExtra = rest
			}
		}
		out[i] = hujsonValueHasComment(&elem)
	}
	if n := len(out); n > 0 {
		sameLine, _, _ := bytes.Cut(permsArr.AfterExtra, []byte("\n"))
		out[n-1] = out[n-1] || hujsonExtraHasComment(sameLine)
	}
	return out
}

func hujsonExtraHasComment(e hujson.Extra) bool {
	return bytes.Contains(e, []byte("//")) || bytes.Contains(e, []byte("/*"))
}

func hujsonValueHasComment(v *hujson.Value) bool {
	for node := range v.All() {
		if hujsonExtraHasComment(node.BeforeExtra) || hujsonExtraHasComment(node.AfterExtra) {
			return true
		}
		switch inner := node.Value.(type) {
		case *hujson.Object:
			if hujsonExtraHasComment(inner.AfterExtra) {
				return true
			}
		case *hujson.Array:
			if hujsonExtraHasComment(inner.AfterExtra) {
				return true
			}
		}
	}
	return false
}

func marshalJSONValue(v jsonValue) json.RawMessage {
	var buf bytes.Buffer
	v.writeJSON(&buf, 0)
	return buf.Bytes()
}

func escapeJSONPointer(token string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(token)
}

// detectIndent returns the indentation before the first top-level member that
// starts its own line, defaulting to two spaces.
func detectIndent(ast hujson.Value) string {
	if obj, ok := ast.Value.(*hujson.Object); ok {
		for _, member := range obj.Members {
			before := string(member.Name.BeforeExtra)
			if nl := strings.LastIndexByte(before, '\n'); nl >= 0 {
				if indent := before[nl+1:]; indent != "" && strings.Trim(indent, " \t") == "" {
					return indent
				}
			}
		}
	}
	return "  "
}

// reindentTabs replaces the leading tabs hujson.Format emits with indent.
func reindentTabs(src, indent string) string {
	if indent == "\t" {
		return src
	}
	lines := strings.Split(src, "\n")
	for i, line := range lines {
		n := len(line) - len(strings.TrimLeft(line, "\t"))
		if n > 0 {
			lines[i] = strings.Repeat(indent, n) + line[n:]
		}
	}
	return strings.Join(lines, "\n")
}
