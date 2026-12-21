// Package plugins holds four example plugins, one per integration level.
// Each is a manifest only; the level 3 capability and the level 4 adapter
// answer at endpoints, and their code lives with the business system.
package plugins

import (
	"embed"
	"strings"
)

//go:embed */plugin.json
var files embed.FS

// Manifest returns a plugin's manifest with ${VAR} placeholders replaced.
func Manifest(name string, vars map[string]string) []byte {
	b, err := files.ReadFile(name + "/plugin.json")
	if err != nil {
		panic(err)
	}
	s := string(b)
	for k, v := range vars {
		s = strings.ReplaceAll(s, "${"+k+"}", v)
	}
	return []byte(s)
}
