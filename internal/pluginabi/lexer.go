package pluginabi

import "strings"

// Lex splits a command line into the tokens shared by the host and plugins.
//
// One leading slash is optional; whitespace separates arguments, single and
// double quotes preserve whitespace, and a backslash escapes the next
// character. Empty arguments are preserved.
func Lex(input string) ([]string, error) {
	tokens := make([]string, 0, 8)
	var current strings.Builder
	started := false
	var quote rune
	escaped := false

	for _, character := range input {
		if escaped {
			current.WriteRune(character)
			started = true
			escaped = false
			continue
		}
		if character == '\\' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if character == quote {
				quote = 0
				started = true
				continue
			}
			current.WriteRune(character)
			started = true
			continue
		}
		switch character {
		case '\'', '"':
			quote = character
			started = true
		case ' ', '\t', '\r', '\n':
			if started {
				tokens = append(tokens, current.String())
				current.Reset()
				started = false
			}
		default:
			current.WriteRune(character)
			started = true
		}
	}
	if escaped {
		return nil, NewError(CategoryInvalidArgument, "command.lex", "命令末尾存在未完成的转义")
	}
	if quote != 0 {
		return nil, NewError(CategoryInvalidArgument, "command.lex", "命令包含未闭合的引号")
	}
	if started {
		tokens = append(tokens, current.String())
	}
	if len(tokens) > 0 {
		tokens[0] = strings.TrimPrefix(tokens[0], "/")
	}
	return tokens, nil
}
