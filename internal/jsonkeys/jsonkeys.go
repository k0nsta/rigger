// Package jsonkeys reads and edits values in JSON documents without reformatting
// the parts of the document that are not being changed.
package jsonkeys

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Get returns the raw JSON value at path. The path uses dots between object
// keys; a dot in a key is escaped as \\.. A missing key returns found=false.
func Get(data []byte, path string) (value json.RawMessage, found bool, err error) {
	parts, err := splitPath(path)
	if err != nil {
		return nil, false, err
	}
	root, err := parse(data)
	if err != nil {
		return nil, false, err
	}
	node := root
	for _, part := range parts {
		if node.kind != '{' {
			return nil, false, nil
		}
		node, found = node.children[part]
		if !found {
			return nil, false, nil
		}
	}
	return append(json.RawMessage(nil), data[node.start:node.end]...), true, nil
}

// Set replaces the value at path, or adds the final key when its parent object
// exists. value must be valid JSON (any value accepted by json.Marshal works).
// Missing intermediate objects are not created.
func Set(data []byte, path string, value any) ([]byte, error) {
	parts, err := splitPath(path)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal JSON value: %w", err)
	}
	if !json.Valid(encoded) {
		return nil, fmt.Errorf("invalid JSON value")
	}
	root, err := parse(data)
	if err != nil {
		return nil, err
	}
	parent := root
	for _, part := range parts[:len(parts)-1] {
		if parent.kind != '{' {
			return nil, fmt.Errorf("parent of %q is not an object", part)
		}
		var found bool
		parent, found = parent.children[part]
		if !found {
			return nil, fmt.Errorf("parent key %q does not exist", part)
		}
	}
	if parent.kind != '{' {
		return nil, fmt.Errorf("parent of %q is not an object", parts[len(parts)-1])
	}
	key := parts[len(parts)-1]
	if existing, ok := parent.children[key]; ok {
		return splice(data, existing.start, existing.end, encoded), nil
	}
	return insertMember(data, parent, key, encoded), nil
}

// Delete removes path. A missing key leaves the document unchanged.
func Delete(data []byte, path string) ([]byte, error) {
	parts, err := splitPath(path)
	if err != nil {
		return nil, err
	}
	root, err := parse(data)
	if err != nil {
		return nil, err
	}
	parent := root
	for _, part := range parts[:len(parts)-1] {
		if parent.kind != '{' {
			return append([]byte(nil), data...), nil
		}
		var ok bool
		parent, ok = parent.children[part]
		if !ok {
			return append([]byte(nil), data...), nil
		}
	}
	if parent.kind != '{' {
		return append([]byte(nil), data...), nil
	}
	target, ok := parent.children[parts[len(parts)-1]]
	if !ok {
		return append([]byte(nil), data...), nil
	}
	if len(parent.keys) == 1 {
		// Keep the object's surrounding whitespace while removing its only member.
		start := skipSpace(data, parent.openEnd)
		end := target.end
		return splice(data, start, end, nil), nil
	}
	// Prefer consuming the following comma. For the last member, consume the
	// comma before it instead, so whitespace around the surrounding object stays.
	commaAfter := skipSpace(data, target.end)
	if commaAfter < len(data) && data[commaAfter] == ',' {
		start := target.memberStart
		// In a multiline object, the newline and indentation immediately
		// before this member belong to its line. Consume them with the member
		// so deleting a non-final member does not leave a blank line behind.
		whitespaceStart := previousNonSpace(data, start) + 1
		if newline := bytes.LastIndexByte(data[whitespaceStart:start], '\n'); newline >= 0 {
			start = whitespaceStart + newline
			if start > 0 && data[start-1] == '\r' {
				start--
			}
		}
		return splice(data, start, commaAfter+1, nil), nil
	}
	commaBefore := bytes.LastIndexByte(data[parent.openEnd:target.memberStart], ',')
	if commaBefore < 0 {
		return nil, fmt.Errorf("invalid object member layout")
	}
	return splice(data, parent.openEnd+commaBefore, target.end, nil), nil
}

type node struct {
	kind        byte
	start, end  int
	openEnd     int
	children    map[string]*node
	keys        []string
	memberStart int
	last        bool
}

func parse(data []byte) (*node, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	root, err := readNode(dec, data)
	if err != nil {
		return nil, fmt.Errorf("parse JSON: %w", err)
	}
	_, err = dec.Token()
	if err != io.EOF {
		if err != nil {
			return nil, fmt.Errorf("parse JSON: %w", err)
		}
		return nil, fmt.Errorf("parse JSON: multiple top-level values")
	}
	return root, nil
}

func readNode(dec *json.Decoder, data []byte) (*node, error) {
	before := int(dec.InputOffset())
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	start := valueStart(data, before)
	n := &node{start: start, children: make(map[string]*node)}
	switch v := tok.(type) {
	case json.Delim:
		n.kind = byte(v)
		switch v {
		case '{':
			n.openEnd = int(dec.InputOffset())
			for dec.More() {
				memberStart := valueStart(data, int(dec.InputOffset()))
				keyToken, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, fmt.Errorf("object key is not a string")
				}
				child, err := readNode(dec, data)
				if err != nil {
					return nil, err
				}
				child.memberStart = memberStart
				n.children[key] = child
				n.keys = append(n.keys, key)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			if len(n.keys) > 0 {
				n.children[n.keys[len(n.keys)-1]].last = true
			}
		case '[':
			for dec.More() {
				if _, err := readNode(dec, data); err != nil {
					return nil, err
				}
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unexpected delimiter %q", v)
		}
	default:
		n.kind = 'v'
	}
	n.end = int(dec.InputOffset())
	if n.kind == '{' || n.kind == '[' {
		n.start = skipSpace(data, start)
		n.end = previousNonSpace(data, n.end) + 1
	}
	return n, nil
}

func insertMember(data []byte, obj *node, key string, value []byte) []byte {
	close := obj.end - 1
	insert := close
	for insert > obj.openEnd && isSpace(data[insert-1]) {
		insert--
	}
	encodedKey, _ := json.Marshal(key)
	member := append(append(encodedKey, []byte(": ")...), value...)
	if len(obj.keys) == 0 {
		return splice(data, insert, insert, member)
	}
	sep := []byte(" ")
	if bytes.Contains(data[obj.openEnd:close], []byte("\n")) {
		first := obj.children[obj.keys[0]].memberStart
		line := bytes.LastIndexByte(data[:first], '\n') + 1
		indent := append([]byte(nil), data[line:first]...)
		sep = append([]byte{'\n'}, indent...)
	}
	addition := append([]byte{','}, sep...)
	addition = append(addition, member...)
	return splice(data, insert, insert, addition)
}

func splice(data []byte, start, end int, replacement []byte) []byte {
	out := make([]byte, 0, len(data)-(end-start)+len(replacement))
	out = append(out, data[:start]...)
	out = append(out, replacement...)
	out = append(out, data[end:]...)
	return out
}

func splitPath(path string) ([]string, error) {
	if path == "" {
		return nil, fmt.Errorf("JSON key path is empty")
	}
	var parts []string
	var part bytes.Buffer
	for i := 0; i < len(path); i++ {
		switch path[i] {
		case '.':
			if part.Len() == 0 {
				return nil, fmt.Errorf("JSON key path %q has an empty segment", path)
			}
			parts = append(parts, part.String())
			part.Reset()
		case '\\':
			i++
			if i >= len(path) || (path[i] != '.' && path[i] != '\\') {
				return nil, fmt.Errorf("JSON key path %q has an invalid escape", path)
			}
			part.WriteByte(path[i])
		default:
			part.WriteByte(path[i])
		}
	}
	if part.Len() == 0 {
		return nil, fmt.Errorf("JSON key path %q has an empty segment", path)
	}
	return append(parts, part.String()), nil
}

func skipSpace(data []byte, i int) int {
	for i < len(data) && isSpace(data[i]) {
		i++
	}
	return i
}

func valueStart(data []byte, i int) int {
	i = skipSpace(data, i)
	if i < len(data) && (data[i] == ':' || data[i] == ',') {
		i = skipSpace(data, i+1)
	}
	return i
}

func previousNonSpace(data []byte, i int) int {
	for i > 0 && isSpace(data[i-1]) {
		i--
	}
	return i - 1
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\r' || b == '\n' }
