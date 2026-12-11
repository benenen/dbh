package dbh

import (
	"runtime/debug"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// version is set by the release build's linker flags.
var version = "dev"

func buildVersion() string {
	if version != "dev" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version
	}

	tag, _, _ := strings.Cut(info.Main.Version, "+")
	if module.IsPseudoVersion(tag) {
		tag, _ = module.PseudoVersionBase(tag)
	}
	if !semver.IsValid(tag) {
		tag = version
	}

	var revision, commitTime string
	var modified bool
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.time":
			commitTime = setting.Value
		case "vcs.modified":
			modified = setting.Value == "true"
		}
	}
	if revision == "" {
		return tag
	}

	details := []string{"commit " + revision[:min(12, len(revision))]}
	if commitTime != "" {
		details = append(details, commitTime)
	}
	if modified {
		details = append(details, "dirty")
	}
	return tag + " (" + strings.Join(details, ", ") + ")"
}
