// Package uncpath reads the address of a folder on a Windows or Samba share. It stands
// alone so that job validation can use it too.
package uncpath

import (
	"errors"
	"strings"
)

// Path is \\Server\Share\Folder. Folder may be empty and uses backslashes.
type Path struct{ Server, Share, Folder string }

func (p Path) String() string {
	text := `\\` + p.Server + `\` + p.Share
	if p.Folder != "" {
		text += `\` + p.Folder
	}
	return text
}

var errPath = errors.New(`Enter a network folder as \\server\share\folder.`)

// Parse accepts the Windows form and the same with forward slashes.
func Parse(text string) (Path, error) {
	text = strings.ReplaceAll(strings.TrimSpace(text), "/", `\`)
	if !strings.HasPrefix(text, `\\`) {
		return Path{}, errPath
	}
	parts := strings.Split(strings.TrimRight(text[2:], `\`), `\`)
	if len(parts) < 2 || !ValidServer(parts[0]) || len(text) > 4000 {
		return Path{}, errPath
	}
	for _, part := range parts[1:] {
		if strings.TrimSpace(part) == "" || part == "." || part == ".." || strings.ContainsAny(part, `<>:"|?*`) || strings.ContainsFunc(part, func(r rune) bool { return r < 32 }) {
			return Path{}, errPath
		}
	}
	return Path{Server: parts[0], Share: parts[1], Folder: strings.Join(parts[2:], `\`)}, nil
}

// ValidServer accepts a computer name, a full host name or an IPv4 address.
func ValidServer(name string) bool {
	if name == "" || len(name) > 253 || strings.Trim(name, ".-") != name {
		return false
	}
	for _, r := range name {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
