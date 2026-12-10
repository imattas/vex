package lexer

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DecodeStringLiteral returns the value represented by a Vex string or raw
// string literal. The lexer validates source literals; this function also
// validates its input for callers that hold token text independently.
func DecodeStringLiteral(text string) (string, error) {
	if len(text) >= 2 && text[0] == '`' && text[len(text)-1] == '`' {
		return text[1 : len(text)-1], nil
	}
	if len(text) < 2 || text[0] != '"' || text[len(text)-1] != '"' {
		return "", fmt.Errorf("expected a quoted Vex string")
	}
	body := text[1 : len(text)-1]
	var out strings.Builder
	for i := 0; i < len(body); {
		if body[i] != '\\' {
			if body[i] == '\n' || body[i] == '\r' {
				return "", fmt.Errorf("newline in quoted literal")
			}
			r, size := utf8.DecodeRuneInString(body[i:])
			if r == utf8.RuneError && size == 1 {
				return "", fmt.Errorf("invalid UTF-8 in string literal")
			}
			out.WriteString(body[i : i+size])
			i += size
			continue
		}
		i++
		if i >= len(body) {
			return "", fmt.Errorf("trailing escape in string literal")
		}
		switch body[i] {
		case '\\':
			out.WriteByte('\\')
			i++
		case '"':
			out.WriteByte('"')
			i++
		case 'n':
			out.WriteByte('\n')
			i++
		case 'r':
			out.WriteByte('\r')
			i++
		case 't':
			out.WriteByte('\t')
			i++
		case '0':
			out.WriteByte(0)
			i++
		case 'u':
			i++
			if i >= len(body) || body[i] != '{' {
				return "", fmt.Errorf("expected '{' after \\u")
			}
			i++
			start := i
			for i < len(body) && body[i] != '}' {
				i++
			}
			if i == len(body) || start == i {
				return "", fmt.Errorf("malformed Unicode escape")
			}
			value, err := strconv.ParseUint(body[start:i], 16, 32)
			if err != nil || value > utf8.MaxRune || value >= 0xD800 && value <= 0xDFFF {
				return "", fmt.Errorf("escape is not a Unicode scalar value")
			}
			out.WriteRune(rune(value))
			i++
		default:
			return "", fmt.Errorf("invalid escape sequence")
		}
	}
	return out.String(), nil
}

// DecodeCharacterLiteral returns the Unicode scalar represented by a Vex
// character literal. The lexer validates source text; this function also
// validates token text supplied independently.
func DecodeCharacterLiteral(text string) (rune, error) {
	if len(text) < 3 || text[0] != '\'' || text[len(text)-1] != '\'' {
		return 0, fmt.Errorf("expected a single-quoted character literal")
	}
	body := text[1 : len(text)-1]
	var normalized strings.Builder
	for i := 0; i < len(body); i++ {
		if body[i] == '\\' && i+1 < len(body) {
			switch body[i+1] {
			case '\'':
				normalized.WriteByte('\'')
				i++
				continue
			case '"':
				return 0, fmt.Errorf("escape does not match the quoted literal")
			}
		}
		if body[i] == '"' {
			normalized.WriteByte('\\')
		}
		normalized.WriteByte(body[i])
	}
	value, err := DecodeStringLiteral(`"` + normalized.String() + `"`)
	if err != nil {
		return 0, err
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) != 1 {
		return 0, fmt.Errorf("character literal must contain exactly one Unicode scalar")
	}
	r, _ := utf8.DecodeRuneInString(value)
	return r, nil
}

// DecodeByteStringLiteral returns the bytes represented by a b"..." literal.
// The accepted escape forms match the byte-mode lexer rules.
func DecodeByteStringLiteral(text string) ([]byte, error) {
	if len(text) < 3 || text[0] != 'b' || text[1] != '"' || text[len(text)-1] != '"' {
		return nil, fmt.Errorf("expected a byte string literal")
	}
	body := text[2 : len(text)-1]
	decoded := make([]byte, 0, len(body))
	for i := 0; i < len(body); {
		if body[i] != '\\' {
			if body[i] == '\n' || body[i] == '\r' {
				return nil, fmt.Errorf("newline in quoted literal")
			}
			if body[i] >= 0x80 {
				return nil, fmt.Errorf("byte strings may contain only ASCII literal characters")
			}
			decoded = append(decoded, body[i])
			i++
			continue
		}
		i++
		if i >= len(body) {
			return nil, fmt.Errorf("trailing escape in byte string literal")
		}
		switch body[i] {
		case '\\':
			decoded = append(decoded, '\\')
			i++
		case '"':
			decoded = append(decoded, '"')
			i++
		case 'n':
			decoded = append(decoded, '\n')
			i++
		case 'r':
			decoded = append(decoded, '\r')
			i++
		case 't':
			decoded = append(decoded, '\t')
			i++
		case '0':
			decoded = append(decoded, 0)
			i++
		case 'x':
			i++
			if i+2 > len(body) || !isHexByte(body[i]) || !isHexByte(body[i+1]) {
				return nil, fmt.Errorf("expected two hexadecimal digits after \\x")
			}
			value, err := strconv.ParseUint(body[i:i+2], 16, 8)
			if err != nil {
				return nil, fmt.Errorf("invalid byte escape")
			}
			decoded = append(decoded, byte(value))
			i += 2
		default:
			return nil, fmt.Errorf("invalid escape sequence in byte string literal")
		}
	}
	return decoded, nil
}

func isHexByte(value byte) bool {
	return value >= '0' && value <= '9' || value >= 'a' && value <= 'f' || value >= 'A' && value <= 'F'
}

// ParseFloatLiteral parses a Vex decimal float literal after removing its
// optional type suffix and separators. Finite underflow follows IEEE rounding;
// overflow remains an error.
func ParseFloatLiteral(text string) (float64, error) {
	text = strings.TrimSuffix(strings.TrimSuffix(text, "f32"), "f64")
	value, err := strconv.ParseFloat(strings.ReplaceAll(text, "_", ""), 64)
	if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange && !math.IsInf(value, 0) && !math.IsNaN(value) {
		return value, nil
	}
	return value, err
}
