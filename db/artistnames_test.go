package db

import (
	"slices"
	"testing"
)

func testNames() ArtistNames {
	n := ArtistNames{
		separator: separatorFor([]string{"•", "feat."}),
		aliases:   map[string]string{"Beyonce": "Beyoncé", "Jay Z": "JAY-Z", "Earth, Wind and Fire": "Earth, Wind & Fire"},
		protected: map[string]string{},
	}
	for _, name := range []string{"Tyler, The Creator", "Earth, Wind & Fire", "Earth, Wind and Fire", "A • B"} {
		parts, seps := n.pieces(name)
		n.protected[span(parts, seps, 0, len(parts))] = name
	}
	return n
}

func TestSplitArtists(t *testing.T) {
	n := testNames()
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"Sematary, Ghost Mountain", []string{"Sematary", "Ghost Mountain"}},
		{"Tyler, The Creator", []string{"Tyler, The Creator"}},
		{"Tyler,The Creator , Kali Uchis", []string{"Tyler, The Creator", "Kali Uchis"}},
		{"Kali Uchis, Tyler, The Creator", []string{"Kali Uchis", "Tyler, The Creator"}},
		{"Tyler", []string{"Tyler"}},
		{"a, a, a", []string{"a"}},
		{"Bladee • Ecco2k", []string{"Bladee", "Ecco2k"}},
		{"Bladee • Ecco2k • Thaiboy Digital, Yung Lean", []string{"Bladee", "Ecco2k", "Thaiboy Digital", "Yung Lean"}},
		{"Bladee  •Ecco2k", []string{"Bladee  •Ecco2k"}},
		{"Drake feat. Rihanna", []string{"Drake", "Rihanna"}},
		{"⣎⡇ꉺლ༽இ•̛)ྀ◞", []string{"⣎⡇ꉺლ༽இ•̛)ྀ◞"}},
		{"AC/DC", []string{"AC/DC"}},
		{"Tyler, The Creator • Kali Uchis", []string{"Tyler, The Creator", "Kali Uchis"}},
		{"A  •  B, C", []string{"A • B", "C"}},
		{" , ", nil},
	} {
		if got := n.Split(c.in); !slices.Equal(got, c.want) {
			t.Errorf("Split(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCanonicalArtist(t *testing.T) {
	n := testNames()
	for _, c := range []struct{ in, want string }{
		{"Beyonce", "Beyoncé"},
		{"Beyonce, Jay Z", "Beyoncé, JAY-Z"},
		{"Kendrick Lamar,Beyonce", "Kendrick Lamar, Beyoncé"},
		{" Beyonce , Jay Z ", "Beyoncé, JAY-Z"},
		{"Beyoncé, Beyonce", "Beyoncé"},
		{"Beyonce,, Jay Z", "Beyoncé, JAY-Z"},
		{"Tyler, The Creator, Beyonce", "Tyler, The Creator, Beyoncé"},
		{"Earth,Wind and Fire", "Earth, Wind & Fire"},
		// untouched unless a former name is in it, so other formatting is kept
		{"Kendrick Lamar,SZA", "Kendrick Lamar,SZA"},
		{"Tyler,The Creator", "Tyler,The Creator"},
		{"beyonce", "beyonce"},
		{"", ""},
	} {
		if got := n.Canonical(c.in); got != c.want {
			t.Errorf("Canonical(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := n.Resolve("Jay Z"); got != "JAY-Z" {
		t.Errorf("Resolve(%q) = %q", "Jay Z", got)
	}
}
