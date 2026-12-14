package kb

import "testing"

func TestSlugifyCrystalCompatibility(t *testing.T) {
	cases := map[string]string{
		"Error Handling in Go":                           "error-handling-in-go",
		"SURVIVE — Multi-Weapon Turret Game (Bevy/Rust)": "survive-multi-weapon-turret-game-bevyrust",
		"Olek's Modular Shell Config":                    "oleks-modular-shell-config",
		"Dopasowanie nasadzeń do zdjęcia z drona":        "dopasowanie-nasadzeń-do-zdjęcia-z-drona",
		"snake_case survives":                            "snake_case-survives",
		"":                                               "",
	}
	for input, want := range cases {
		if got := Slugify(input); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestTenthHoursHalfEvenAndNegative(t *testing.T) {
	cases := map[int32]string{
		387:   "6.4", // exactly 6.45h rounds to the even tenth
		393:   "6.6", // exactly 6.55h rounds upward because 6.5 is odd
		-3996: "-66.6",
		-39:   "-0.6",
		-45:   "-0.8",
	}
	for minutes, want := range cases {
		if got := TenthHours(minutes); got != want {
			t.Errorf("TenthHours(%d) = %q, want %q", minutes, got, want)
		}
	}
}

func TestRedactDatabaseURL(t *testing.T) {
	got := redactDatabaseURL("postgres://olek:secret@localhost:5432/kb_mcp")
	if got != "postgres://olek:***@localhost:5432/kb_mcp" {
		t.Fatalf("password was not redacted: %q", got)
	}
}

func TestParseRefOverflowMatchesCrystalArgumentError(t *testing.T) {
	_, _, ok, err := ParseRef("x-999999999999999999999")
	if ok {
		t.Fatal("overflowing numeric tail unexpectedly resolved")
	}
	if err == nil || err.Error() != `Invalid Int32: "999999999999999999999"` {
		t.Fatalf("ParseRef overflow error = %v", err)
	}
}

func TestStripBlankEdgesPreservesContentIndentation(t *testing.T) {
	body := "\n\n    indented code\n  next\n\n"
	want := "    indented code\n  next"
	if got := StripBlankEdges(body); got != want {
		t.Fatalf("StripBlankEdges() = %q, want %q", got, want)
	}
}
