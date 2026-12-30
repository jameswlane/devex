package agentdoctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// MCPStatus reports whether an existing MCP config file parsed cleanly.
type MCPStatus string

const (
	MCPStatusOK      MCPStatus = "ok"
	MCPStatusInvalid MCPStatus = "invalid"
)

// MCPConfigResult holds the validation outcome for a single MCP config file.
// Error messages never quote file contents — only sanitized error positions.
type MCPConfigResult struct {
	Path   string    `json:"path"`
	Format MCPFormat `json:"format"`
	Status MCPStatus `json:"status"`
	Error  string    `json:"error,omitempty"`
}

var yamlLineRegexp = regexp.MustCompile(`line\s+(\d+)`)

// validateMCPConfig reads and parses a single existing MCP config file.
// It never includes file contents or raw parser excerpts in the returned error.
func validateMCPConfig(probe Probe, spec MCPConfigSpec, resolvedPath string) MCPConfigResult {
	res := MCPConfigResult{
		Path:   resolvedPath,
		Format: spec.Format,
	}
	data, err := probe.ReadFile(resolvedPath)
	if err != nil {
		res.Status = MCPStatusInvalid
		res.Error = "invalid: unreadable file"
		return res
	}

	var parseErr string
	switch spec.Format {
	case MCPFormatJSON:
		parseErr = parseJSONMCP(data, spec.ServersKey)
	case MCPFormatJSONC, MCPFormatJSONComments:
		stripped, ok := stripJSONC(data, spec.Format == MCPFormatJSONC)
		if !ok {
			parseErr = "invalid: unterminated block comment"
		} else {
			parseErr = parseJSONMCP(stripped, spec.ServersKey)
		}
	case MCPFormatTOML:
		parseErr = parseTOMLMCP(data, spec.ServersKey)
	case MCPFormatYAML:
		parseErr = parseYAMLMCP(data, spec.ServersKey)
	default:
		parseErr = "invalid: unsupported format"
	}

	if parseErr != "" {
		res.Status = MCPStatusInvalid
		res.Error = parseErr
		return res
	}
	res.Status = MCPStatusOK
	return res
}

func parseJSONMCP(data []byte, serversKey string) string {
	var doc map[string]any
	// Offset counts the offending byte, so the error is one before it. The added
	// space gives input that ends too early an offending byte as well.
	if err := json.Unmarshal(append(data[:len(data):len(data)], ' '), &doc); err != nil {
		var syntaxErr *json.SyntaxError
		if errors.As(err, &syntaxErr) {
			line, col := offsetToLineCol(data, syntaxErr.Offset-1)
			return fmt.Sprintf("invalid: syntax error at line %d, column %d", line, col)
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			// Only the top-level value has a fixed type, and its Offset is inside or
			// after the value depending on the kind. Point at where it starts.
			start := len(data) - len(bytes.TrimLeft(data, " \t\r\n"))
			line, col := offsetToLineCol(data, int64(start))
			return fmt.Sprintf("invalid: unexpected value type at line %d, column %d", line, col)
		}
		return "invalid: malformed JSON"
	}
	if serversKey != "" && doc != nil {
		if raw, exists := doc[serversKey]; exists && raw != nil {
			if _, ok := raw.(map[string]any); !ok {
				return fmt.Sprintf("invalid: %s must be an object", serversKey)
			}
		}
	}
	return ""
}

func parseTOMLMCP(data []byte, serversKey string) string {
	var doc map[string]any
	if _, err := toml.Decode(string(data), &doc); err != nil {
		var parseErr toml.ParseError
		if errors.As(err, &parseErr) && parseErr.Position.Line > 0 {
			if parseErr.Position.Col > 0 {
				return fmt.Sprintf("invalid: syntax error at line %d, column %d", parseErr.Position.Line, parseErr.Position.Col)
			}
			return fmt.Sprintf("invalid: syntax error at line %d", parseErr.Position.Line)
		}
		return "invalid: malformed TOML"
	}
	if serversKey != "" && doc != nil {
		if raw, exists := doc[serversKey]; exists && raw != nil {
			if _, ok := raw.(map[string]any); !ok {
				return fmt.Sprintf("invalid: %s must be a table", serversKey)
			}
		}
	}
	return ""
}

func parseYAMLMCP(data []byte, serversKey string) string {
	node, extra, err := decodeYAML(bytes.NewReader(data))
	if err != nil {
		if bytes.HasPrefix(data, []byte("\xff\xfe")) || bytes.HasPrefix(data, []byte("\xfe\xff")) {
			return "invalid: malformed YAML" // UTF-16, which can't be split into lines by byte
		}
		return fmt.Sprintf("invalid: syntax error at line %d", yamlErrorLine(data))
	}
	if extra != nil {
		return fmt.Sprintf("invalid: more than one YAML document (the second starts at line %d)", extra.Line)
	}
	if len(node.Content) == 0 {
		return ""
	}
	root := node.Content[0]
	if root.Kind != yaml.MappingNode && root.Kind != 0 {
		return fmt.Sprintf("invalid: expected mapping at line %d", root.Line)
	}
	if serversKey != "" && root.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(root.Content); i += 2 {
			k := root.Content[i]
			v := root.Content[i+1]
			if k.Value == serversKey && v.Kind != yaml.MappingNode && v.Tag != "!!null" {
				return fmt.Sprintf("invalid: %s must be a mapping at line %d", serversKey, v.Line)
			}
		}
	}
	return ""
}

// decodeYAML returns the first document and, if there is one, the second.
// yaml.Unmarshal ignores everything after the first document. Goose, the one
// agent with a YAML config, refuses a file with a second one.
func decodeYAML(data io.Reader) (first yaml.Node, second *yaml.Node, err error) {
	decoder := yaml.NewDecoder(data)
	if err = decoder.Decode(&first); err == nil {
		second = new(yaml.Node)
		err = decoder.Decode(second)
	}
	if err != nil {
		second = nil
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return first, second, err
}

// yamlErrorLine returns the line of the syntax error in data. The line in the
// library's own message can't be used as it is: for some errors it is the line
// above the start of the surrounding mapping, list or value, and for some it is
// left out. This takes the later of two lines that are never past the error.
func yamlErrorLine(data []byte) int {
	return max(yamlMessageLine(data), yamlValidLines(data)+1)
}

// yamlMessageLine returns the line in the library's message, or 0. The message
// leaves out line 1, so an added line in front makes that line 2.
func yamlMessageLine(data []byte) int {
	_, _, err := decodeYAML(io.MultiReader(strings.NewReader("\n"), bytes.NewReader(data)))
	if err == nil {
		return 0
	}
	m := yamlLineRegexp.FindStringSubmatch(err.Error())
	if len(m) != 2 {
		return 0
	}
	line, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return line - 1
}

// maxYAMLSearchBytes bounds what yamlValidLines parses, to about a second. Only a
// list, mapping or quote left open in a file of thousands of lines gets there.
const maxYAMLSearchBytes = 16 << 20

// yamlValidLines returns how many lines from the start of data are valid without
// the rest, or 0 if finding out takes too long.
func yamlValidLines(data []byte) int {
	// The error is in what the library has read so far. Leaving out later lines
	// can't help.
	reader := bytes.NewReader(data)
	_, _, _ = decodeYAML(reader)
	end := len(data) - reader.Len()
	for parsed := 0; parsed < maxYAMLSearchBytes; parsed += end {
		if end = bytes.LastIndexByte(data[:max(end-1, 0)], '\n') + 1; end == 0 {
			break
		}
		if _, _, err := decodeYAML(bytes.NewReader(data[:end])); err == nil {
			return bytes.Count(data[:end], []byte("\n"))
		}
	}
	return 0
}

func offsetToLineCol(data []byte, offset int64) (int, int) {
	line := 1
	col := 1
	limit := int(offset)
	if limit > len(data) {
		limit = len(data)
	}
	if limit < 0 {
		limit = 0
	}
	for i := 0; i < limit; i++ {
		if data[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

// stripJSONC blanks comments (and trailing commas when allowed) outside strings with spaces,
// keeping newlines so parser error positions still match the original file.
func stripJSONC(data []byte, trailingCommas bool) ([]byte, bool) {
	out := make([]byte, len(data))
	copy(out, data)
	inString := false
	var prev byte // last byte outside whitespace and comments
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inString {
			switch c {
			case '\\':
				i++
			case '"':
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
			prev = c
		case c == '/' && i+1 < len(out) && out[i+1] == '/':
			for ; i < len(out) && out[i] != '\n'; i++ {
				out[i] = ' '
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			out[i], out[i+1] = ' ', ' '
			closed := false
			for i += 2; i < len(out); i++ {
				if out[i] == '*' && i+1 < len(out) && out[i+1] == '/' {
					out[i], out[i+1] = ' ', ' '
					i++
					closed = true
					break
				}
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
			if !closed {
				return nil, false
			}
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
		case c == ',' && trailingCommas:
			// A trailing comma follows a member. A lone one, as in {,}, is an error.
			followsMember := prev != 0 && !bytes.ContainsRune([]byte("{[,:"), rune(prev))
			if next := nextSignificant(out, i+1); followsMember && (next == '}' || next == ']') {
				out[i] = ' '
			}
			prev = c
		default:
			prev = c
		}
	}
	return out, true
}

// nextSignificant returns the next byte after start that is not whitespace or
// the start of a comment, or 0 at end of input.
func nextSignificant(data []byte, start int) byte {
	for i := start; i < len(data); i++ {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			continue
		case '/':
			if i+1 < len(data) && data[i+1] == '/' {
				for ; i < len(data) && data[i] != '\n'; i++ {
				}
				continue
			}
			if i+1 < len(data) && data[i+1] == '*' {
				for i += 2; i+1 < len(data) && (data[i] != '*' || data[i+1] != '/'); i++ {
				}
				i++
				continue
			}
		}
		return data[i]
	}
	return 0
}
