package db

import "testing"

func TestCanonicalArtist(t *testing.T) {
	aliases := map[string]string{"Beyonce": "Beyoncé", "Jay Z": "JAY-Z"}
	for _, c := range []struct{ in, want string }{
		{"Beyonce", "Beyoncé"},
		{"Beyonce, Jay Z", "Beyoncé, JAY-Z"},
		{"Kendrick Lamar,Beyonce", "Kendrick Lamar, Beyoncé"},
		{" Beyonce , Jay Z ", "Beyoncé, JAY-Z"},
		{"Beyoncé, Beyonce", "Beyoncé"},
		{"Beyonce,, Jay Z", "Beyoncé, JAY-Z"},
		// untouched unless a former name is in it, so other formatting is kept
		{"Kendrick Lamar,SZA", "Kendrick Lamar,SZA"},
		{"beyonce", "beyonce"},
		{"", ""},
	} {
		if got := CanonicalArtist(aliases, c.in); got != c.want {
			t.Errorf("CanonicalArtist(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
