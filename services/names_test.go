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
