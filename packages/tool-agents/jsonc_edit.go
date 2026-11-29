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
// diffed per key; arrays and scalars that changed are replaced whole. The
// result is formatted and re-indented to match the original file.
func patchJSONC(ast hujson.Value, before string, orig, updated *jsonObject) (string, error) {
	var ops []jsonPatchOp
	diffJSONObjects("", orig, updated, &ops)
	if len(ops) == 0 {
		return before, nil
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

func diffJSONObjects(prefix string, orig, updated *jsonObject, ops *[]jsonPatchOp) {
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
			diffJSONObjects(path, oldObj, newObj, ops)
			continue
		}
		oldArr, oldIsArr := old.(*jsonArray)
		newArr, newIsArr := e.Value.(*jsonArray)
		if oldIsArr && newIsArr {
			diffJSONArrays(path, oldArr, newArr, ops)
			continue
		}
		if !jsonSemanticEqual(old, e.Value) {
			*ops = append(*ops, jsonPatchOp{Op: "replace", Path: path, Value: marshalJSONValue(e.Value)})
		}
	}
}

// diffJSONArrays keeps the elements of orig that appear, in order, in
// updated, so their comments survive; it removes the rest and inserts the new
// elements at their positions.
func diffJSONArrays(path string, orig, updated *jsonArray, ops *[]jsonPatchOp) {
	keptOrig := make([]bool, len(orig.Items))
	keptNew := make([]bool, len(updated.Items))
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
