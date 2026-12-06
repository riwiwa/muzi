package web

// Main web UI controller

import (
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"os"

	"muzi/config"
	"muzi/db"
	"muzi/scrobble"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// 50 MiB
const maxHeaderSize int64 = 50 * 1024 * 1024

func serverAddrStr() string {
	return config.Get().Server.Address
}

// Holds all the parsed HTML templates
var templates *template.Template

// Static files (CSS, JS, images) served under /files/, apart from uploads
var staticFiles fs.FS

// Functions available in the HTML templates
var funcMap = template.FuncMap{
	"sub":                 sub,
	"add":                 add,
	"div":                 div,
	"mod":                 mod,
	"formatInt":           formatInt,
	"formatTimestamp":     formatTimestamp,
	"formatTimestampFull": formatTimestampFull,
	"urlquery":            url.QueryEscape,
	"getArtistNames":      GetArtistNames,
	"pct":                 pct,
	"dayLabel":            dayLabel,
	"feedTime":            feedTime,
	"withParams":          withParams,
	"hue":                 hue,
	"initial":             initial,
	"artName":             artName,
	"dict":                dict,
	"rank":                rank,
	"periods":             periods,
	"rhythmViews":         func() []periodOption { return rhythmViews },
	"hours":               hours,
	"weekdays":            func() []string { return weekdayInitials },
	"limits":              limits,
	"hourLabel":           hourLabel,
}

// Loads the page templates (*.gohtml) and static files; call before Start. main passes the
// copies embedded in the binary, so muzi runs from any directory.
func Init(templateFiles, static fs.FS) error {
	t, err := template.New("").Funcs(funcMap).ParseFS(templateFiles, "*.gohtml")
	if err != nil {
		return err
	}
	templates = t
	staticFiles = static
	return nil
}

// Returns T/F if a user is found in the users table
func hasUsers(ctx context.Context) bool {
	var count int
	err := db.Pool.QueryRow(ctx, "SELECT COUNT(*) FROM users;").Scan(&count)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error checking for users: %v\n", err)
		return false
	}
	return count > 0
}

// Controls what is displayed at the root URL.
// If logged in: Logged in user's profile page.
// If logged out: Login page.
// If no users in DB yet: Create account page.
func rootHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hasUsers(r.Context()) {
			http.Redirect(w, r, "/createaccount", http.StatusSeeOther)
			return
		}

		username := getLoggedInUsername(r)
		if username == "" {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}

		http.Redirect(w, r, "/profile/"+username, http.StatusSeeOther)
	}
}

// Serves all pages at the specified address.
func Start() {
	addr := config.Get().Server.Address
	r := chi.NewRouter()
	r.Use(middleware.Logger)
	r.Use(csrfMiddleware)
	// uploads live on disk (they're written at runtime); everything else is built in
	uploads := http.FileServer(noListingFS{http.Dir(config.Get().Storage.UploadsDir)})
	r.Handle("/files/uploads/*", http.StripPrefix("/files/uploads", uploads))
	r.Handle("/files/*", http.StripPrefix("/files", http.FileServer(noListingFS{http.FS(staticFiles)})))
	r.Get("/", rootHandler())
	r.Get("/login", loginPageHandler())
	r.Post("/logout", logoutHandler())
	// logging out is a POST so other sites can't do it with a link; old links just go home
	r.Get("/logout", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	r.Get("/createaccount", createAccountPageHandler())
	r.Get("/profile/{username}", profilePageHandler())
	r.Get("/profile/{username}/artist/{artist}", artistPageHandler())
	r.Get("/profile/{username}/song/{artist}/{song}", songPageHandler())
	r.Get("/profile/{username}/album/{artist}/{album}", albumPageHandler())
	r.Get("/profile/{username}/album/{album}", func(w http.ResponseWriter, r *http.Request) {
		username := chi.URLParam(r, "username")
		albumTitle, _ := url.QueryUnescape(chi.URLParam(r, "album"))
		userId, err := getUserIdByUsername(r.Context(), username)
		if err != nil {
			http.Error(w, "User not found", http.StatusNotFound)
			return
		}
		if !canViewProfile(r, userId) {
			http.Error(w, "User not found", http.StatusNotFound)
			return
		}
		albums, _, _ := db.SearchAlbums(userId, albumTitle)
		if len(albums) > 0 {
			album := albums[0]
			artist, _ := db.GetArtistById(album.ArtistId)
			http.Redirect(w, r, "/profile/"+username+"/album/"+url.QueryEscape(artist.Name)+"/"+url.QueryEscape(album.Title), http.StatusSeeOther)
			return
		}
		http.Error(w, "Album not found", http.StatusNotFound)
	})
	r.Post("/profile/{username}/artist/{id}/edit", editArtistHandler())
	r.Post("/profile/{username}/song/{id}/edit", editSongHandler())
	r.Post("/profile/{username}/album/{id}/edit", editAlbumHandler())
	r.Patch("/api/artist/{id}/edit", artistInlineEditHandler())
	r.Patch("/api/song/{id}/edit", songInlineEditHandler())
	r.Patch("/api/album/{id}/edit", albumInlineEditHandler())
	r.Patch("/api/artist/{id}/batch", artistBatchEditHandler())
	r.Patch("/api/song/{id}/batch", songBatchEditHandler())
	r.Patch("/api/album/{id}/batch", albumBatchEditHandler())
	r.Post("/api/scrobble/delete", deleteScrobbleHandler())
	r.Post("/api/scrobble/edit", editScrobblesHandler())
	r.Post("/api/upload/image", imageUploadHandler())
	r.Post("/api/fetch-image", fetchImageHandler())
	r.Get("/search", searchHandler())
	r.Get("/import", importPageHandler())
	r.Post("/loginsubmit", loginSubmit)
	r.Post("/createaccountsubmit", createAccount)
	r.Post("/import/lastfm", importLastFMHandler)
	r.Post("/import/spotify", importSpotifyHandler)
	r.Post("/import/apple", importAppleHandler)
	r.Get("/import/lastfm/progress", importLastFMProgressHandler)
	r.Get("/import/spotify/progress", importSpotifyProgressHandler)
	r.Get("/scrobble", scrobblePageHandler())
	r.Get("/grid", gridPageHandler())
	r.Post("/scrobble", scrobbleSubmitHandler())

	r.Handle("/2.0", scrobble.NewLastFMHandler())
	r.Handle("/2.0/", scrobble.NewLastFMHandler())
	r.Post("/1/submit-listens", http.HandlerFunc(scrobble.NewListenbrainzHandler().ServeHTTP))
	r.Get("/1/validate-token", scrobble.ValidateListenbrainzToken)
	r.Get("/1/user/{username}/listens", lbListensHandler)
	r.Get("/1/user/{username}/playing-now", lbPlayingNowHandler)
	r.Get("/1/user/{username}/listen-count", lbListenCountHandler)
	r.Route("/scrobble/spotify", func(r chi.Router) {
		r.Get("/authorize", http.HandlerFunc(scrobble.NewSpotifyHandler().ServeHTTP))
		r.Get("/callback", http.HandlerFunc(scrobble.NewSpotifyHandler().ServeHTTP))
	})

	r.Get("/settings/spotify-connect", spotifyConnectHandler)
	r.Get("/settings", settingsPageHandler())
	r.Post("/settings/generate-apikey", generateAPIKeyHandler)
	r.Post("/settings/update-spotify", updateSpotifyCredentialsHandler)
	r.Post("/settings/update-pfp", updateProfilePictureHandler)
	r.Post("/settings/update-bio", updateBioHandler)
	r.Post("/settings/update-visibility", updateVisibilityHandler)
	r.Post("/settings/update-timezone", updateTimezoneHandler)
	r.Post("/settings/update-artist-separators", updateArtistSeparatorsHandler)
	r.Post("/settings/change-password", changePasswordHandler)
	r.Post("/settings/delete-account", deleteAccountHandler)
	fmt.Printf("WebUI starting on %s\n", addr)
	prot := http.NewCrossOriginProtection()
	http.ListenAndServe(addr, prot.Handler(r))
}
