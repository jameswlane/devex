package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

// The functions in this file change single values of a JSON file with comments
// and leave every other byte as it is.

// jsonMember returns the value of key, or nil. Windows Terminal uses the last
// one of a repeated key.
func jsonMember(object *hujson.Object, key string) *hujson.Value {
	if i := memberIndex(object, key); i >= 0 {
		return &object.Members[i].Value
	}
	return nil
}

func memberIndex(object *hujson.Object, key string) int {
	for i, member := range slices.Backward(object.Members) {
		if memberName(member) == key {
			return i
		}
	}
	return -1
}

func memberName(member hujson.ObjectMember) string {
	name, _ := member.Name.Value.(hujson.Literal)
	return name.String()
}

// jsonText returns the value of a text member, or "".
func jsonText(object *hujson.Object, key string) string {
	value := jsonMember(object, key)
	if value == nil {
		return ""
	}
	if text, ok := value.Value.(hujson.Literal); ok && text.Kind() == '"' {
		return text.String()
	}
	return ""
}

// plainJSON decodes a value without its comments.
func plainJSON(value hujson.Value) (decoded any, err error) {
	plain := value.Clone()
	plain.Standardize()
	err = json.Unmarshal(plain.Pack(), &decoded)
	return decoded, err
}

// sameJSON compares values, not their spelling: 11 equals 11.0.
func sameJSON(a, b hujson.Value) bool {
	left, leftErr := plainJSON(a)
	right, rightErr := plainJSON(b)
	return leftErr == nil && rightErr == nil && reflect.DeepEqual(left, right)
}

// rawJSON is the exact text of a value, without the space around it.
func rawJSON(value hujson.Value) string {
	return string(hujson.Value{Value: value.Value}.Pack())
}

// commentAtColon reports whether there is a comment between the name and the value.
func commentAtColon(member hujson.ObjectMember) bool {
	return len(bytes.TrimSpace(slices.Concat(member.Name.AfterExtra, member.Value.BeforeExtra))) > 0
}

// hasComment reports whether there is a comment inside the value.
func hasComment(value hujson.Value) bool {
	outer := hujson.Value{Value: value.Value}
	inner := outer.Clone()
	text := inner.Pack()
	inner.Standardize() // replaces comments with spaces of the same length
	for i, char := range inner.Pack() {
		if text[i] == '/' && char == ' ' {
			return true
		}
	}
	return false
}

// jsonStyle is how the file is laid out.
type jsonStyle struct{ newline, unit string }

func styleOf(content []byte, root *hujson.Object) jsonStyle {
	style := jsonStyle{newline: "\n", unit: "    "}
	if bytes.Contains(content, []byte("\r\n")) {
		style.newline = "\r\n"
	}
	if len(root.Members) > 0 {
		if _, indent, ok := lastLine(root.Members[0].Name.BeforeExtra); ok && indent != "" {
			style.unit = indent
		}
	}
	return style
}

// lastLine splits an extra at its last line break, when only space follows it.
func lastLine(extra hujson.Extra) (before, indent string, ok bool) {
	i := bytes.LastIndexByte(extra, '\n')
	if i < 0 || len(bytes.TrimSpace(extra[i:])) > 0 {
		return "", "", false
	}
	return string(extra[:i+1]), string(extra[i+1:]), true
}

// value renders a configured value for a line with this indent.
func (s jsonStyle) value(wanted any, indent string) (hujson.Value, error) {
	var out strings.Builder
	if err := s.write(&out, wanted, indent); err != nil {
		return hujson.Value{}, err
	}
	return hujson.Parse([]byte(out.String()))
}

func (s jsonStyle) write(out *strings.Builder, wanted any, indent string) error {
	inner := indent + s.unit
	switch wanted := wanted.(type) {
	case map[string]any:
		if len(wanted) == 0 {
			out.WriteString("{}")
			return nil
		}
		for i, key := range keysInOrder(wanted) {
			out.WriteString(map[bool]string{true: "{", false: ","}[i == 0] + s.newline + inner)
			if err := writeScalar(out, key); err != nil {
				return err
			}
			out.WriteString(": ")
			if err := s.write(out, wanted[key], inner); err != nil {
				return err
			}
		}
		out.WriteString(s.newline + indent + "}")
	case []any:
		if len(wanted) == 0 {
			out.WriteString("[]")
			return nil
		}
		for i, item := range wanted {
			out.WriteString(map[bool]string{true: "[", false: ","}[i == 0] + s.newline + inner)
			if err := s.write(out, item, inner); err != nil {
				return err
			}
		}
		out.WriteString(s.newline + indent + "]")
	default:
		return writeScalar(out, wanted)
	}
	return nil
}

func writeScalar(out *strings.Builder, value any) error {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("encode a setting: %w", err)
	}
	out.Write(bytes.TrimRight(text.Bytes(), "\n"))
	return nil
}

// keysInOrder puts the keys that name an item first.
func keysInOrder(object map[string]any) []string {
	keys := slices.Sorted(maps.Keys(object))
	rank := func(key string) int { return slices.Index([]string{"name", "guid"}, key) }
	slices.SortStableFunc(keys, func(a, b string) int { return rank(b) - rank(a) })
	return keys
}

// jsonSlot is the space before the end of an object or array, where a new
// last item goes.
type jsonSlot struct {
	// end is the space and comments before the closing bracket.
	end *hujson.Extra
	// first is the space before the first item, or nil in an empty one.
	first hujson.Extra
	// last is the space after the last item. It is nil without a trailing comma.
	last *hujson.Extra
}

func objectSlot(object *hujson.Object) jsonSlot {
	slot := jsonSlot{end: &object.AfterExtra}
	if n := len(object.Members); n > 0 {
		slot.first, slot.last = object.Members[0].Name.BeforeExtra, &object.Members[n-1].Value.AfterExtra
	}
	return slot
}

func arraySlot(array *hujson.Array) jsonSlot {
	slot := jsonSlot{end: &array.AfterExtra}
	if n := len(array.Elements); n > 0 {
		slot.first, slot.last = array.Elements[0].BeforeExtra, &array.Elements[n-1].AfterExtra
	}
	return slot
}

// open makes room for a new last item in a container whose own line has this
// indent. It returns the space that goes before and after the item, and the
// item's indent. A comment after the earlier last item stays with that item.
func (s jsonStyle) open(slot jsonSlot, indent string) (before, after hujson.Extra, inner string) {
	comment := bytes.TrimRight(*slot.end, " \t\r\n")
	tail := slices.Clone((*slot.end)[len(comment):])
	inner = indent + s.unit
	lead := s.newline + inner
	if slot.last != nil {
		if *slot.last != nil {
			after = hujson.Extra("") // keep the trailing comma
		}
		if _, used, ok := lastLine(slot.first); ok {
			inner = used
			lead = s.newline + inner
		} else if len(comment) == 0 {
			lead = " " // the items are on one line
		}
	} else if !bytes.ContainsRune(tail, '\n') {
		tail = hujson.Extra(s.newline + indent)
	}
	before = slices.Concat(comment, []byte(lead))
	*slot.end = tail
	return before, after, inner
}

func (s jsonStyle) addMember(object *hujson.Object, key string, wanted any, indent string) (hujson.Value, error) {
	slot := objectSlot(object)
	end := slices.Clone(*slot.end)
	before, after, inner := s.open(slot, indent)
	value, err := s.value(wanted, inner)
	if err != nil {
		*slot.end = end
		return hujson.Value{}, err
	}
	value.BeforeExtra, value.AfterExtra = hujson.Extra(" "), after
	object.Members = append(object.Members, hujson.ObjectMember{
		Name: hujson.Value{BeforeExtra: before, Value: hujson.String(key)}, Value: value,
	})
	return value, nil
}

func (s jsonStyle) addElement(array *hujson.Array, wanted any, indent string) (hujson.Value, error) {
	slot := arraySlot(array)
	end := slices.Clone(*slot.end)
	before, after, inner := s.open(slot, indent)
	value, err := s.value(wanted, inner)
	if err != nil {
		*slot.end = end
		return hujson.Value{}, err
	}
	value.BeforeExtra, value.AfterExtra = before, after
	array.Elements = append(array.Elements, value)
	return value, nil
}

// removeMember and removeElement take one item out and keep the comments that
// stand around it.
func removeMember(object *hujson.Object, i int) {
	member := object.Members[i]
	next := &object.AfterExtra
	if i+1 < len(object.Members) {
		next = &object.Members[i+1].Name.BeforeExtra
	} else if i > 0 {
		endWith(&object.Members[i-1].Value.AfterExtra, member.Value.AfterExtra, next)
	}
	keepComments(next, member.Name.BeforeExtra, member.Value.AfterExtra)
	object.Members = slices.Delete(object.Members, i, i+1)
	if len(object.Members) == 0 {
		closeUp(&object.AfterExtra)
	}
}

func removeElement(array *hujson.Array, i int) {
	element := array.Elements[i]
	next := &array.AfterExtra
	if i+1 < len(array.Elements) {
		next = &array.Elements[i+1].BeforeExtra
	} else if i > 0 {
		endWith(&array.Elements[i-1].AfterExtra, element.AfterExtra, next)
	}
	keepComments(next, element.BeforeExtra, element.AfterExtra)
	array.Elements = slices.Delete(array.Elements, i, i+1)
	if len(array.Elements) == 0 {
		closeUp(&array.AfterExtra)
	}
}

// closeUp writes an emptied object or array as {} or [].
func closeUp(end *hujson.Extra) {
	if len(bytes.TrimSpace(*end)) == 0 {
		*end = nil
	}
}

// endWith makes an item the last one, with a trailing comma only if the
// removed one had it.
func endWith(last *hujson.Extra, removed hujson.Extra, next *hujson.Extra) {
	if removed == nil {
		*next = slices.Concat(*last, *next)
		*last = nil
	} else if *last == nil {
		*last = hujson.Extra("")
	}
}

// keepComments puts the comments around a removed item before next.
func keepComments(next *hujson.Extra, before, after hujson.Extra) {
	kept, end := splitComments(before)
	if text, textEnd := splitComments(bytes.TrimLeft(after, " \t\r\n")); len(text) > 0 {
		if end == nil {
			end = []byte(" ")
		}
		kept, end = slices.Concat(kept, end, text), textEnd
	}
	// A // comment needs its line end, or it would swallow what comes next.
	if bytes.HasPrefix(bytes.TrimLeft(*next, " \t\r"), []byte("\n")) {
		end = nil
	}
	*next = slices.Concat(kept, end, *next)
}

// splitComments cuts the space after the last comment. end is the line end of
// that comment when it is a // one, and nil otherwise.
func splitComments(extra []byte) (comments, end []byte) {
	comments = bytes.TrimRight(extra, " \t\r\n")
	for i := 0; i < len(comments); i++ {
		rest := comments[i:]
		switch {
		case bytes.HasPrefix(rest, []byte("//")):
			length := bytes.IndexByte(rest, '\n')
			if length < 0 {
				tail := extra[len(comments):]
				return comments, tail[:bytes.IndexByte(tail, '\n')+1]
			}
			i += length
		case bytes.HasPrefix(rest, []byte("/*")):
			i += bytes.Index(rest, []byte("*/")) + 1
		}
	}
	return comments, nil
}
