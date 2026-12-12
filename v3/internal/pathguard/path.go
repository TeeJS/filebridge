// Package pathguard defines the portable names accepted at the write boundary.
// All filesystem operations must additionally use os.Root; lexical checks alone
// do not protect against symlinks or a changed directory tree.
package pathguard

import (
	"fmt"
	"path"
	"strings"
	"unicode"
)

func Relative(name string) error {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || path.Clean(name) != name {
		return fmt.Errorf("use a nonempty relative path with forward slashes")
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimRight(part, ". ") != part {
			return fmt.Errorf("unsafe path component")
		}
		if strings.HasPrefix(strings.ToLower(part), ".filebridge3-") {
			return fmt.Errorf("path uses FileBridge's reserved recovery prefix")
		}
		for _, r := range part {
			if unicode.IsControl(r) || strings.ContainsRune(`<>:"|?*`, r) {
				return fmt.Errorf("path contains a nonportable character")
			}
		}
		base := strings.TrimRight(strings.ToUpper(strings.SplitN(part, ".", 2)[0]), " ")
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || base == "CONIN$" || base == "CONOUT$" || numberedDevice(base) {
			return fmt.Errorf("path contains a Windows device name")
		}
	}
	return nil
}

func numberedDevice(s string) bool {
	runes := []rune(s)
	return len(runes) == 4 && (strings.HasPrefix(s, "COM") || strings.HasPrefix(s, "LPT")) && strings.ContainsRune("123456789¹²³", runes[3])
}

// DriveName matches the existing Google Drive for Desktop character mapping.
// Call Relative afterwards: a provider name is not automatically a safe path.
func DriveName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return ' '
		}
		return r
	}, name)
	name = strings.TrimSpace(strings.TrimRight(name, ". "))
	if name == "" {
		return "_"
	}
	return name
}
