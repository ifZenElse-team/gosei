package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// readFiles parses .env files in order; later files override earlier ones.
// Missing files are skipped.
func readFiles(paths []string) (map[string]string, error) {
	values := map[string]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
		if err := parseDotenv(string(data), values); err != nil {
			return nil, fmt.Errorf("config: %s:%w", path, err)
		}
	}
	return values, nil
}

// ReadDotenv parses the contents of a .env file, the way Load reads one,
// into its variables and their values. A variable set to nothing is there
// with an empty value; a commented-out one is not. Errors name the line.
func ReadDotenv(data []byte) (map[string]string, error) {
	values := map[string]string{}
	if err := parseDotenv(string(data), values); err != nil {
		return nil, err
	}
	return values, nil
}

// parseDotenv understands the common subset of the .env format:
//
//	# comment
//	KEY=value            # trailing comment
//	export KEY=value
//	KEY="quoted # value\nwith escapes"
//	KEY='literal value'
//
// Errors are prefixed with the line number.
func parseDotenv(data string, into map[string]string) error {
	data = strings.TrimPrefix(data, "\uFEFF")
	for i, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))

		key, raw, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" || strings.ContainsAny(key, " \t") {
			return fmt.Errorf("%d: want KEY=value", i+1)
		}
		value, err := parseDotenvValue(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%d: %s: %w", i+1, key, err)
		}
		into[key] = value
	}
	return nil
}

func parseDotenvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	switch raw[0] {
	case '\'':
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", errors.New("unterminated single quote")
		}
		return raw[1 : 1+end], trailing(raw[2+end:])
	case '"':
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			switch c := raw[i]; c {
			case '"':
				return b.String(), trailing(raw[i+1:])
			case '\\':
				i++
				if i == len(raw) {
					return "", errors.New("unterminated double quote")
				}
				switch raw[i] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				case 'r':
					b.WriteByte('\r')
				default:
					b.WriteByte(raw[i])
				}
			default:
				b.WriteByte(c)
			}
		}
		return "", errors.New("unterminated double quote")
	}
	// Unquoted: a comment starts at a '#' preceded by whitespace.
	for i := 1; i < len(raw); i++ {
		if raw[i] == '#' && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			return strings.TrimSpace(raw[:i]), nil
		}
	}
	return raw, nil
}

func trailing(rest string) error {
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.HasPrefix(rest, "#") {
		return nil
	}
	return fmt.Errorf("unexpected text after closing quote: %q", rest)
}
