package db

import (
	"regexp"
	"slices"
	"testing"
)

func testNames() ArtistNames {
	delimiters := []string{"•", "feat."}
	n := ArtistNames{
		separator: separatorFor(delimiters),
		known:     map[string]string{},
		aliases:   map[string]string{"Beyonce": "Beyoncé", "Jay Z": "JAY-Z", "Earth, Wind and Fire": "Earth, Wind & Fire"},
		splits:    map[string]string{"xaviersobased & ksuuvi": "xaviersobased, ksuuvi", "Duo": "Jay Z • Solo"},
		protected: map[string]string{},
	}
	for _, name := range []string{"Offset", "Bladee", "Lil Durk", "Future", "Drake", "Simon & Garfunkel", "Diplo", "Yhapojj"} {
		n.addKnown(name)
	}
	n.featSeparator = regexp.MustCompile(n.separator.String() + `|\s+(?i:feat\.?|ft\.?|featuring)\s+`)
	for _, name := range []string{"Tyler, The Creator", "Earth, Wind & Fire", "Earth, Wind and Fire", "A • B", "Simon & Garfunkel"} {
		n.protect(name)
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
		// an artist split into several reads as them
		{"xaviersobased & ksuuvi", "xaviersobased, ksuuvi"},
		{"xaviersobased & ksuuvi, ksuuvi", "xaviersobased, ksuuvi"},
		{"Duo", "JAY-Z, Solo"},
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

func TestSplitTitle(t *testing.T) {
	for _, c := range []struct{ in, base, featured string }{
		{"Seen A Lot Of Things (feat. ksuuvi)", "Seen A Lot Of Things", "ksuuvi"},
		{"10K Froze (feat. Yung Lean, Bladee and Killavesi)", "10K Froze", "Yung Lean, Bladee and Killavesi"},
		{"Alive (with Offset & 2 Chainz)", "Alive", "Offset & 2 Chainz"},
		{"Song [Feat. A] (Live)", "Song (Live)", "A"},
		{"Baby I'm Yours - feat. Irfrane", "Baby I'm Yours", "Irfrane"},
		{"bladeecity Ft. Yung Lean", "bladeecity", "Yung Lean"},
		{"Song (FEATURING A) (with B)", "Song", "A, B"},
		// capitalized "With" is usually part of the title
		{"Benzo (With Me Eternal)", "Benzo (With Me Eternal)", ""},
		{"Song feat. A (Remix)", "Song feat. A (Remix)", ""},
		{"(feat. X)", "(feat. X)", "X"},
		{"Featuring", "Featuring", ""},
		// a "main artist feat. X" note in brackets isn't a credit
		{"Baby (Lil Baby feat. DaBaby)", "Baby (Lil Baby feat. DaBaby)", ""},
		{"Body (Remix) [feat. ArrDee, E1 (3x3), Darkoo]", "Body (Remix)", "ArrDee, E1 (3x3), Darkoo"},
		{"Where Are Ü Now ( feat. Diplo and Skrillex )", "Where Are Ü Now", "Diplo and Skrillex"},
	} {
		base, featured := SplitTitle(c.in)
		if base != c.base || featured != c.featured {
			t.Errorf("SplitTitle(%q) = %q, %q; want %q, %q", c.in, base, featured, c.base, c.featured)
		}
	}
}

func TestCredits(t *testing.T) {
	n := testNames()
	for _, c := range []struct {
		text, title string
		want        []string
	}{
		{"xaviersobased", "Seen A Lot Of Things (feat. ksuuvi)", []string{"xaviersobased", "ksuuvi"}},
		{"Yung Lean", "10K Froze (feat. Yung Lean, Bladee and Killavesi)", []string{"Yung Lean", "Bladee", "Killavesi"}},
		{"Future", "Alive (with Offset & 2 Chainz)", []string{"Future", "Offset", "2 Chainz"}},
		{"A", "Song (feat. Simon & Garfunkel)", []string{"A", "Simon & Garfunkel"}},
		{"A", "Song (feat. Earth, Wind & Fire)", []string{"A", "Earth, Wind & Fire"}},
		{"A", "Song (feat. Jay Z)", []string{"A", "JAY-Z"}},
		{"A", "Song (feat. xaviersobased & ksuuvi)", []string{"A", "xaviersobased", "ksuuvi"}},
		{"Bladee • Ecco2k", "Plain", []string{"Bladee", "Ecco2k"}},
		{"A", "Where Are Ü Now ( feat. Diplo and Skrillex )", []string{"A", "Diplo", "Skrillex"}},
		{"A", "Switches & Dracs (with Lil Durk feat. EST Gee)", []string{"A", "Lil Durk", "EST Gee"}},
		{"A", "I Can't Save You [with Future & feat. Don Toliver]", []string{"A", "Future", "Don Toliver"}},
		{"A", "Body (Remix) [feat. ArrDee, E1 (3x3)]", []string{"A", "ArrDee", "E1 (3x3)"}},
		// joined names neither of which the user has are one artist
		{"A", "EAT SPIT! (feat. Royal & the Serpent)", []string{"A", "Royal & the Serpent"}},
		{"A", "Dominick [with Joe Reisman's Orchestra and Chorus]", []string{"A", "Joe Reisman's Orchestra and Chorus"}},
		{"A", "wake up ft. osamason prod ok", []string{"A", "osamason"}},
		{"A", "Chill Bill (feat. J. Davi$ & Spooks)", []string{"A", "J. Davi$", "Spooks"}},
		{"A", "12.38 (feat. 21 Savage, Ink & Kadhja Bonet)", []string{"A", "21 Savage", "Ink", "Kadhja Bonet"}},
		{"A", "Captain Crunch (feat. Babyface Ray, Sada Baby, & Icewear Vezzo)", []string{"A", "Babyface Ray", "Sada Baby", "Icewear Vezzo"}},
		{"A", "CHOPPA (with Chief Keef, feat.Trippie Redd)", []string{"A", "Chief Keef", "Trippie Redd"}},
		{"A", "Santa Baby (with Henri René & His Orchestra)", []string{"A", "Henri René & His Orchestra"}},
		{"A", "Song (with Drake & The Neptunes)", []string{"A", "Drake", "The Neptunes"}},
		{"Nettspend", "On Me (feat. yhapojj)", []string{"Nettspend", "Yhapojj"}},
		{"A", "Song (feat. offset & someone)", []string{"A", "Offset", "someone"}},
		{"A", "Scared Of Love (with instrumental by Ghost Loft)", []string{"A"}},
	} {
		if got := n.Credits(c.text, c.title); !slices.Equal(got, c.want) {
			t.Errorf("Credits(%q, %q) = %q, want %q", c.text, c.title, got, c.want)
		}
	}
	if text, artists := n.Single("xaviersobased & ksuuvi"); text != "xaviersobased, ksuuvi" ||
		!slices.Equal(artists, []string{"xaviersobased", "ksuuvi"}) {
		t.Errorf("Single of a split artist = %q, %q", text, artists)
	}
	if got := n.SingleCredits("Tyler, The Creator", "EARFQUAKE (feat. Playboi Carti)"); !slices.Equal(got,
		[]string{"Tyler, The Creator", "Playboi Carti"}) {
		t.Errorf("SingleCredits = %q", got)
	}
}
