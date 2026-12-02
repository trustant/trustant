package main

import (
	"strings"
	"testing"
)

// Importing a Lovable project has its own button (issue #258) and is no longer
// a row in the Add App starter list.
func TestApplistImportFromLovableButton(t *testing.T) {
	page := htmlCode(readWebFile(t, "web/applist.html"))
	for _, want := range []string{
		`onclick="showAddModal('lovable')"`,
		`onclick="showAddModal()"`,
		"if (addAppMode === 'lovable') return { own: true, lovable: true };",
		"payload.source = 'lovable'",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("applist.html is missing %q", want)
		}
	}
	for _, gone := range []string{"'Lovable project repo'", "__lovable__", "LOVABLE_STARTER"} {
		if strings.Contains(page, gone) {
			t.Errorf("applist.html still contains %q", gone)
		}
	}
}
