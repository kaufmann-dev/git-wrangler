package cli

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type licenseTemplate struct {
	id             string
	requiresHolder bool
	gnuNotice      bool
	noticeInBody   bool
	textFile       string
}

type licenseOptions struct {
	target       targetOptions
	confirmation confirmationOptions
	template     licenseTemplate
	holder       string
	year         int
	overwrite    bool
}

type licenseRemoveOptions struct {
	target       targetOptions
	confirmation confirmationOptions
}

func licenseOptionsFromCommand(a *app, cmd *cobra.Command) (licenseOptions, bool) {
	licenseType, ok := requiredStringFlag(a, cmd, "type", "License type: ")
	if !ok {
		return licenseOptions{}, false
	}
	template, ok := licenseTemplateByID(licenseType)
	if !ok {
		a.plainErrorf("unsupported license type %q. Supported types: %s.", licenseType, strings.Join(supportedLicenseIDs(), ", "))
		return licenseOptions{}, false
	}
	holder := stringFlagValue(cmd, "name")
	if template.requiresHolder {
		var holderOK bool
		holder, holderOK = requiredStringFlag(a, cmd, "name", "Copyright holder name: ")
		if !holderOK {
			return licenseOptions{}, false
		}
	}
	year := intFlagValue(cmd, "year")
	if year <= 0 {
		a.plainErrorf("--year must be a positive integer.")
		return licenseOptions{}, false
	}
	return licenseOptions{
		target:       targetOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
		template:     template,
		holder:       holder,
		year:         year,
		overwrite:    boolFlagValue(cmd, "overwrite"),
	}, true
}

func runLicense(a *app, cmd *cobra.Command, args []string) int {
	opts, ok := licenseOptionsFromCommand(a, cmd)
	if !ok {
		return 1
	}
	if !requireGit(a, "license") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}
	content, err := renderLicense(opts.template, opts.year, opts.holder)
	if err != nil {
		a.error(err.Error())
		return 1
	}
	existing := []repo{}
	for _, r := range repos {
		if fileExists(filepath.Join(r.dir, "LICENSE")) {
			existing = append(existing, r)
		}
	}
	overwriteConfirmed := true
	if opts.overwrite && len(existing) > 0 {
		if !opts.confirmation.yes {
			renderTargets(a, repositoryTargets(existing))
		}
		confirmation := confirmOrSkip(a, opts.confirmation.yes, fmt.Sprintf("Overwrite existing LICENSE files in %s?", repositoryCount(len(existing))))
		if confirmation == confirmationUnavailable || confirmation == confirmationCancelled {
			return 1
		}
		overwriteConfirmed = confirmation == confirmationAccepted
		if !overwriteConfirmed {
			renderStatusLine(a, a.stdout, statusSkip, "declined", "existing LICENSE files were kept")
		}
	}
	created, overwritten, skipped, failed := 0, 0, 0, 0
	for _, r := range repos {
		path := filepath.Join(r.dir, "LICENSE")
		existed := fileExists(path)
		if existed && !opts.overwrite {
			renderStatusLine(a, a.stdout, statusSkip, r.display, "LICENSE already exists; use --overwrite to replace it")
			skipped++
			continue
		}
		if existed && !overwriteConfirmed {
			skipped++
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			renderErrorBlock(a, r.display+": could not write LICENSE", err.Error())
			failed++
			continue
		}
		if existed {
			renderChanged(a, r.display, "replaced LICENSE")
			overwritten++
		} else {
			renderChanged(a, r.display, "created LICENSE")
			created++
		}
	}
	renderSummary(a, changedCount(a, "created", created), changedCount(a, "overwritten", overwritten), skippedCount(a, skipped), failedCount(a, failed))
	return failureCode(failed)
}

func licenseRemoveOptionsFromCommand(cmd *cobra.Command) licenseRemoveOptions {
	return licenseRemoveOptions{
		target:       targetOptionsFromCommand(cmd),
		confirmation: confirmationOptionsFromCommand(cmd),
	}
}

func runLicenseRemove(a *app, cmd *cobra.Command, args []string) int {
	opts := licenseRemoveOptionsFromCommand(cmd)
	if !requireGit(a, "license remove") {
		return 1
	}
	repos, code := selectRepositories(a, opts.target.repositories)
	if len(repos) == 0 {
		return code
	}

	summary := func(removed, unchanged, skipped, failed int) {
		renderSummary(a, changedCount(a, "removed", removed), unchangedCount(a, "unchanged", unchanged), skippedCount(a, skipped), failedCount(a, failed))
	}
	candidates := make([]repo, 0, len(repos))
	unchanged, failed := 0, 0
	for _, r := range repos {
		path := filepath.Join(r.dir, "LICENSE")
		info, err := os.Lstat(path)
		switch {
		case os.IsNotExist(err):
			unchanged++
		case err != nil:
			renderErrorBlock(a, r.display+": could not inspect LICENSE", err.Error())
			failed++
		case info.IsDir():
			renderErrorBlock(a, r.display+": could not remove LICENSE", "LICENSE is a directory, not a file")
			failed++
		case !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0:
			renderErrorBlock(a, r.display+": could not remove LICENSE", "LICENSE is not a regular file or symbolic link")
			failed++
		default:
			candidates = append(candidates, r)
		}
	}

	if len(candidates) == 0 {
		summary(0, unchanged, 0, failed)
		return failureCode(failed)
	}

	if !opts.confirmation.yes {
		renderTargets(a, repositoryTargets(candidates))
	}
	renderWarning(a, fmt.Sprintf("This operation will permanently remove LICENSE files from %s.", repositoryCount(len(candidates))))
	confirmation := confirmOrSkip(a, opts.confirmation.yes, fmt.Sprintf("Remove LICENSE files from %s?", repositoryCount(len(candidates))))
	if confirmation == confirmationUnavailable || confirmation == confirmationCancelled {
		return 1
	}
	if confirmation == confirmationDeclined {
		renderDeclined(a)
		summary(0, unchanged, len(candidates), failed)
		return failureCode(failed)
	}

	removed := 0
	for _, r := range candidates {
		err := os.Remove(filepath.Join(r.dir, "LICENSE"))
		switch {
		case os.IsNotExist(err):
			unchanged++
		case err != nil:
			renderErrorBlock(a, r.display+": could not remove LICENSE", err.Error())
			failed++
		default:
			renderChanged(a, r.display, "removed LICENSE")
			removed++
		}
	}
	summary(removed, unchanged, 0, failed)
	return failureCode(failed)
}

func supportedLicenseIDs() []string {
	ids := make([]string, 0, len(licenseTemplates))
	for _, template := range licenseTemplates {
		ids = append(ids, template.id)
	}
	return ids
}

func licenseTemplateByID(id string) (licenseTemplate, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, template := range licenseTemplates {
		if template.id == id {
			return template, true
		}
	}
	return licenseTemplate{}, false
}

var licenseTemplates = []licenseTemplate{
	{id: "apache-2.0", requiresHolder: true, textFile: "Apache-2.0.txt"},
	{id: "gpl-3.0", requiresHolder: true, gnuNotice: true, textFile: "GPL-3.0-only.txt"},
	{id: "mit", requiresHolder: true, noticeInBody: true, textFile: "MIT.txt"},
	{id: "0bsd", requiresHolder: true, noticeInBody: true, textFile: "0BSD.txt"},
	{id: "bsd-2-clause", requiresHolder: true, noticeInBody: true, textFile: "BSD-2-Clause.txt"},
	{id: "bsd-3-clause", requiresHolder: true, noticeInBody: true, textFile: "BSD-3-Clause.txt"},
	{id: "bsl-1.0", textFile: "BSL-1.0.txt"},
	{id: "cc0-1.0", textFile: "CC0-1.0.txt"},
	{id: "epl-2.0", requiresHolder: true, textFile: "EPL-2.0.txt"},
	{id: "agpl-3.0", requiresHolder: true, gnuNotice: true, textFile: "AGPL-3.0-only.txt"},
	{id: "gpl-2.0", requiresHolder: true, gnuNotice: true, textFile: "GPL-2.0-only.txt"},
	{id: "lgpl-2.1", requiresHolder: true, gnuNotice: true, textFile: "LGPL-2.1-only.txt"},
	{id: "mpl-2.0", requiresHolder: true, textFile: "MPL-2.0.txt"},
	{id: "unlicense", textFile: "Unlicense.txt"},
}

//go:embed license_templates/*.txt
var licenseTextFS embed.FS

func renderLicense(template licenseTemplate, year int, holder string) (string, error) {
	body, err := embeddedLicenseText(template.textFile)
	if err != nil {
		return "", err
	}
	if template.requiresHolder {
		body = replaceLicensePlaceholders(body, year, holder)
		if !template.noticeInBody {
			body = licenseCopyrightNotice(template, year, holder) + "\n\n" + body
		}
	}
	return strings.TrimRight(body, "\n") + "\n", nil
}

func embeddedLicenseText(name string) (string, error) {
	data, err := licenseTextFS.ReadFile("license_templates/" + name)
	if err != nil {
		return "", fmt.Errorf("embedded license text missing: %s", name)
	}
	return string(data), nil
}

func replaceLicensePlaceholders(body string, year int, holder string) string {
	yearText := strconv.Itoa(year)
	replacements := []struct {
		old string
		new string
	}{
		{"Copyright (C) <year>  <name of author>", fmt.Sprintf("Copyright (C) %d %s", year, holder)},
		{"Copyright (C) year  name of author", fmt.Sprintf("Copyright (C) %d %s", year, holder)},
		{"Copyright (C) yyyy name of author", fmt.Sprintf("Copyright (C) %d %s", year, holder)},
		{"<year>", yearText},
		{"[yyyy]", yearText},
		{"<owner>", holder},
		{"<copyright holders>", holder},
		{"[name of copyright owner]", holder},
		{"<name of author>", holder},
		{"{name license(s), version(s), and exceptions or additional permissions here}", "GNU General Public License, version 2.0"},
	}
	for _, replacement := range replacements {
		body = strings.ReplaceAll(body, replacement.old, replacement.new)
	}
	return body
}

func licenseCopyrightNotice(template licenseTemplate, year int, holder string) string {
	if template.gnuNotice {
		return fmt.Sprintf("Copyright (C) %d %s", year, holder)
	}
	return fmt.Sprintf("Copyright (c) %d %s", year, holder)
}
