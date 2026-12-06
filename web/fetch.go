package web

// Fetches images from links people paste, for the browser, which can't read most sites' images
// itself (they don't allow it across sites). Since the server makes the request, it only connects
// to public internet addresses, so a link can't reach this machine or others on its network.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

var errPrivateAddress = errors.New("that link points to a private address")

// Carrier-grade NAT, which IsPrivate doesn't cover
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// Whether an address is on the public internet, rather than this machine, the local network,
// or reserved
func publicAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !sharedAddressSpace.Contains(addr)
}

// Checks each address the fetcher connects to, after DNS, so a name can't resolve somewhere else
// between a check and the connection
var allowAddress = publicAddress

func dialControl(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !allowAddress(addr) {
		return errPrivateAddress
	}
	return nil
}

const maxImageRedirects = 5

var imageClient = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: 10 * time.Second, Control: dialControl}).DialContext,
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  15 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxImageRedirects {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return errors.New("redirected away from the web")
		}
		return nil
	},
}

// Downloads the image a link points to. Errors are safe to show to the user.
func fetchImage(ctx context.Context, link string) ([]byte, string, error) {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", fmt.Errorf("that isn't a web link")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("that isn't a web link")
	}
	req.Header.Set("User-Agent", "muzi")
	req.Header.Set("Accept", "image/*")
	res, err := imageClient.Do(req)
	if errors.Is(err, errPrivateAddress) {
		return nil, "", errPrivateAddress
	}
	if err != nil {
		return nil, "", fmt.Errorf("couldn't download that link")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("that link answered %s", res.Status)
	}
	if res.ContentLength > maxImageSize {
		return nil, "", fmt.Errorf("images must be under 5MB")
	}
	data, ext, err := readImage(res.Body)
	if err != nil {
		return nil, "", fmt.Errorf("that link isn't an image muzi can use: %w", err)
	}
	return data, ext, nil
}

// POST /api/fetch-image {"url": "..."}: the image at a link, for the logged-in user to crop or
// upload like a file of their own
func fetchImageHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if getLoggedInUsername(r) == "" {
			http.Error(w, "Not logged in", http.StatusUnauthorized)
			return
		}
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			http.Error(w, "Invalid JSON", http.StatusBadRequest)
			return
		}
		data, _, err := fetchImage(r.Context(), req.URL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", http.DetectContentType(data))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(data)
	}
}
