package auth

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// activeInterval is how often lastActiveAt is refreshed, so requests do not
// each write.
const activeInterval = 5 * time.Minute

// touchActive is what the Node auth middleware runs on every authenticated
// request: User.updateActiveAt and Team.updateActiveAt. lastActiveAt (and
// the user's lastActiveIp) is refreshed when it is unset or older than five
// minutes, and the user's client flags record the apps they use. Like
// Node's save({ hooks: false }) it fires no hooks, writes only the fields
// that changed, and bumps updatedAt when it writes. The in-memory records
// are updated too, so the request's handler sees the new values. A failed
// write is logged and does not fail the request (optionalWrite).
func touchActive(e *core.RequestEvent, user, team *core.Record) {
	now := types.NowDateTime()

	fields := map[string]any{}
	if stale(user, now) {
		fields["lastActiveAt"] = now
		fields["lastActiveIp"] = reqctx.NormalizeIP(e.RealIP())
	}
	if flag := ClientFlag(e.Request.UserAgent()); flag != "" {
		flags := map[string]int{}
		_ = user.UnmarshalJSONField("flags", &flags)
		if flags == nil {
			flags = map[string]int{}
		}
		if flags[flag] != 1 {
			flags[flag] = 1
			fields["flags"] = flags
		}
	}
	saveActive(e, user, fields, now)

	if stale(team, now) {
		saveActive(e, team, map[string]any{"lastActiveAt": now}, now)
	}
}

// stale reports whether a record's lastActiveAt is unset or older than
// activeInterval.
func stale(r *core.Record, now types.DateTime) bool {
	last := r.GetDateTime("lastActiveAt")
	return last.IsZero() || last.Time().Before(now.Time().Add(-activeInterval))
}

// saveActive writes fields and updatedAt to r without hooks, and sets them
// on r. It does nothing when fields is empty.
func saveActive(e *core.RequestEvent, r *core.Record, fields map[string]any, now types.DateTime) {
	if len(fields) == 0 {
		return
	}
	params := dbx.Params{"updatedAt": now.String()}
	for k, v := range fields {
		switch v := v.(type) {
		case types.DateTime:
			params[k] = v.String()
		case map[string]int:
			raw, _ := json.Marshal(v)
			params[k] = string(raw)
		default:
			params[k] = v
		}
	}
	_, err := e.App.NonconcurrentDB().Update(r.Collection().Name, params, dbx.HashExp{"id": r.Id}).Execute()
	if err != nil {
		e.App.Logger().Warn("Could not update lastActiveAt", "collection", r.Collection().Name, "id", r.Id, "error", err)
		return
	}
	for k, v := range fields {
		r.Set(k, v)
	}
	r.SetRaw("updatedAt", now)
}

// Client flags (UserFlag) that User.updateActiveAt sets from the request's
// user agent.
const (
	FlagDesktop    = "desktop"
	FlagDesktopWeb = "desktopWeb"
	FlagMobileWeb  = "mobileWeb"
)

// ClientFlag is the client flag User.updateActiveAt sets for a request with
// this User-Agent: FlagDesktop for the desktop app, FlagDesktopWeb or
// FlagMobileWeb for a desktop or mobile browser, "" otherwise.
func ClientFlag(userAgent string) string {
	if strings.Contains(userAgent, "Outline/") {
		return FlagDesktop
	}
	desktop, mobile := deviceKind(userAgent)
	switch {
	case desktop:
		return FlagDesktopWeb
	case mobile:
		return FlagMobileWeb
	}
	return ""
}

// uaDevice is what express-useragent's getOS and getPlatform find out about
// a user agent that decides isDesktop and isMobile.
type uaDevice struct {
	desktopOS, mobileOS, androidOrSamsung bool
}

// uaRule is one case of getOS or getPlatform: the first whose pattern
// matches decides, and set (nil for a case with no flag that matters here)
// records what it found.
type uaRule struct {
	pattern *regexp.Regexp
	set     func(*uaDevice)
}

// ci compiles a case-insensitive pattern, as express-useragent's are.
func ci(pattern string) *regexp.Regexp { return regexp.MustCompile("(?i)" + pattern) }

var (
	desktopOS = func(d *uaDevice) { d.desktopOS = true }
	mobileOS  = func(d *uaDevice) { d.mobileOS = true }
	android   = func(d *uaDevice) { d.mobileOS, d.androidOrSamsung = true, true }
	samsung   = func(d *uaDevice) { d.androidOrSamsung = true }

	// uaOS is getOS: Windows, Linux, Chrome OS and OS X are desktops; Windows
	// Phone, iPad, iPhone, Bada and iOS mobiles.
	uaOS = []uaRule{
		{ci(`windows nt (6\.[0-3]|10\.0|5\.[0-2])`), desktopOS},
		{ci(`windows phone 8\.[01]`), mobileOS},
		{ci(`linux`), desktopOS},
		{ci(`cros`), desktopOS},
		{ci(`wii|playstation 3|playstation portable`), nil},
		{ci(`os x`), desktopOS},
		{ci(`\(ipad.*os \d+[._]\d+`), mobileOS},
		{ci(`\(iphone.*os \d+[._]\d+`), mobileOS},
		{ci(`bada/\d+\.\d+`), mobileOS},
		{ci(`curl/\d+\.\d+\.\d+`), nil},
		{ci(`ios`), mobileOS},
	}

	// uaPlatform is getPlatform.
	uaPlatform = []uaRule{
		{ci(`windows nt`), nil},
		{ci(`windows phone`), mobileOS},
		{ci(`macintosh`), nil},
		{ci(`curl`), nil},
		{ci(`electron`), nil},
		{ci(`android`), android},
		{ci(`blackberry`), mobileOS},
		{ci(`linux`), nil},
		{ci(`wii`), nil},
		{ci(`playstation`), nil},
		{ci(`ipad|ipod|iphone`), mobileOS},
		{ci(`samsung`), samsung},
	}

	uaMobile = ci(`mobile|^ios-`)
)

// deviceKind is isDesktop and isMobile of express-useragent's parse, which
// the Node server's userAgent middleware runs (testMobile).
func deviceKind(userAgent string) (desktop, mobile bool) {
	source := strings.TrimSpace(userAgent)
	var d uaDevice
	for _, rules := range [][]uaRule{uaOS, uaPlatform} {
		for _, r := range rules {
			if r.pattern.MatchString(source) {
				if r.set != nil {
					r.set(&d)
				}
				break
			}
		}
	}
	desktop = d.desktopOS
	mobile = !desktop && d.androidOrSamsung
	if d.mobileOS || uaMobile.MatchString(source) {
		desktop, mobile = false, true
	}
	return desktop, mobile
}
