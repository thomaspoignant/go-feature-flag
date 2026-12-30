package prove

import (
	"regexp"
	"strconv"
)

var versionPattern = regexp.MustCompile(`^(v?)(\d{1,9})\.(\d{1,9})(\.\d{1,9})?`)

// VersionsNear gives a version below and one above the version at the start of text, and nothing for another text. A
// generator of users needs them to reach the rules that compare versions.
func VersionsNear(text string) []string {
	m := versionPattern.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	major, _ := strconv.Atoi(m[2])
	minor, _ := strconv.Atoi(m[3])
	patch := ""
	if m[4] != "" {
		patch = ".0"
	}
	below := m[1] + "0.0" + patch
	if major > 0 {
		below = m[1] + strconv.Itoa(major-1) + "." + m[3] + patch
	}
	return []string{below, m[1] + m[2] + "." + strconv.Itoa(minor+1) + patch}
}
