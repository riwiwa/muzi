package web

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestPublicAddress(t *testing.T) {
	for addr, public := range map[string]bool{
		"93.184.216.34":    true,
		"2606:4700::1111":  true,
		"127.0.0.1":        false,
		"10.0.0.35":        false,
		"192.168.1.1":      false,
		"172.16.0.1":       false,
		"169.254.169.254":  false,
		"100.64.0.1":       false,
		"0.0.0.0":          false,
		"::1":              false,
		"fe80::1":          false,
		"fd00::1":          false,
		"::ffff:127.0.0.1": false,
		"::ffff:10.0.0.1":  false,
		"224.0.0.1":        false,
	} {
		if got := publicAddress(netip.MustParseAddr(addr)); got != public {
			t.Errorf("publicAddress(%s) = %v, want %v", addr, got, public)
		}
	}
}

func pngBytes(t *testing.T) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFetchImage(t *testing.T) {
	img := pngBytes(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/cover.png", func(w http.ResponseWriter, r *http.Request) { w.Write(img) })
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>not an image</html>")) })
	mux.HandleFunc("/huge", func(w http.ResponseWriter, r *http.Request) {
		w.Write(img)
		w.Write(make([]byte, maxImageSize))
	})
	mux.HandleFunc("/gone", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("/to-file", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx := context.Background()

	// the test server is on this machine, which links mustn't reach
	if _, _, err := fetchImage(ctx, srv.URL+"/cover.png"); !errors.Is(err, errPrivateAddress) {
		t.Fatalf("fetching from this machine: %v, want errPrivateAddress", err)
	}

	allowAddress = func(netip.Addr) bool { return true }
	defer func() { allowAddress = publicAddress }()
	data, ext, err := fetchImage(ctx, srv.URL+"/cover.png")
	if err != nil || ext != ".png" || !bytes.Equal(data, img) {
		t.Errorf("fetching an image: %d bytes, %q, %v", len(data), ext, err)
	}
	for path, want := range map[string]string{
		"/page":    "isn't an image",
		"/huge":    "under 5MB",
		"/gone":    "404",
		"/to-file": "couldn't download",
	} {
		if _, _, err := fetchImage(ctx, srv.URL+path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("fetching %s: %v, want an error saying %q", path, err, want)
		}
	}
	for _, link := range []string{"file:///etc/passwd", "ftp://example.com/x.png", "not a link", "http://"} {
		if _, _, err := fetchImage(ctx, link); err == nil || !strings.Contains(err.Error(), "isn't a web link") {
			t.Errorf("fetching %q: %v, want it refused as not a web link", link, err)
		}
	}
}

// A public site can't send the fetcher to this machine with a redirect
func TestFetchImageRedirectToPrivate(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(pngBytes(t)) }))
	defer local.Close()
	public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(local.URL, "127.0.0.1", "localhost", 1)+"/x.png", http.StatusFound)
	}))
	defer public.Close()

	// let only the first connection through, as if it were to a public address
	connections := 0
	allowAddress = func(netip.Addr) bool { connections++; return connections == 1 }
	defer func() { allowAddress = publicAddress }()
	if _, _, err := fetchImage(context.Background(), public.URL+"/redirect"); !errors.Is(err, errPrivateAddress) {
		t.Errorf("following a redirect to this machine: %v, want errPrivateAddress", err)
	}
}
