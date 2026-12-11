package services

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestValidSiteName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"demo", true},
		{"my-site", true},
		{"site2", true},
		{"a", true},
		{"123", true},
		{strings.Repeat("a", 63), true}, // longest allowed

		{"", false},
		{strings.Repeat("a", 64), false}, // one too long
		{"My-Site", false},               // capitals
		{"my site", false},               // space
		{"my_site", false},               // underscore
		{"my.site", false},               // dot
		{"..", false},                    // path traversal
		{"../etc", false},
		{"a/b", false},  // slash would create nested folders
		{`a\b`, false},  // Windows path separator
		{"café", false}, // non-ASCII
		{"demo\n", false},
	}
	for _, tc := range cases {
		if got := ValidSiteName(tc.name); got != tc.want {
			t.Errorf("ValidSiteName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestNewDeploymentIDFormat(t *testing.T) {
	format := regexp.MustCompile(`^\d{8}T\d{6}-[0-9a-f]{8}$`)
	before := time.Now().UTC().Truncate(time.Second)
	id := NewDeploymentID()
	after := time.Now().UTC()

	if !format.MatchString(id) {
		t.Fatalf("id %q does not match YYYYMMDDTHHMMSS-xxxxxxxx", id)
	}

	// The prefix is the current UTC time, so ids sort in upload order:
	// a fixed-width timestamp sorts the same as text and as time.
	stamp, err := time.Parse("20060102T150405", id[:15])
	if err != nil {
		t.Fatal(err)
	}
	if stamp.Before(before) || stamp.After(after) {
		t.Errorf("timestamp %v is not between %v and %v", stamp, before, after)
	}
}

func TestNewDeploymentIDUnique(t *testing.T) {
	// Many ids in the same second must still differ: that is what the
	// random suffix is for.
	seen := make(map[string]bool)
	for i := 0; i < 1000; i++ {
		id := NewDeploymentID()
		if seen[id] {
			t.Fatalf("duplicate id %s after %d ids", id, i)
		}
		seen[id] = true
	}
}

func TestCheckSiteDetails(t *testing.T) {
	cases := []struct {
		name, title, description string
		ok                       bool
	}{
		{"both set", "My Site", "A landing page", true},
		{"both empty", "", "", true},
		{"title at the limit", strings.Repeat("a", MaxTitleLength), "", true},
		{"title over the limit", strings.Repeat("a", MaxTitleLength+1), "", false},
		{"title with a newline", "line one\nline two", "", false},
		{"title with a carriage return", "a\rb", "", false},
		{"description over several lines", "", "first line\nsecond line", true},
		// Lengths count characters: 1000 two-byte characters are allowed.
		{"description at the limit", "", strings.Repeat("é", MaxDescriptionLength), true},
		{"description over the limit", "", strings.Repeat("é", MaxDescriptionLength+1), false},
	}
	for _, tc := range cases {
		msg := CheckSiteDetails(tc.title, tc.description)
		if ok := msg == ""; ok != tc.ok {
			t.Errorf("%s: CheckSiteDetails = %q, want ok=%v", tc.name, msg, tc.ok)
		}
	}
}
