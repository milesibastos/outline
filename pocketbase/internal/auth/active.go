package auth

import (
	"maps"
	"regexp"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

// Client flags (UserFlag) that User.updateActiveAt sets from the request's
// user agent.
const (
	FlagDesktop    = "desktop"
	FlagDesktopWeb = "desktopWeb"
	FlagMobileWeb  = "mobileWeb"
)

// ClientFlag is the client flag User.updateActiveAt sets for a request with
// this User-Agent: FlagDesktop for the desktop app, FlagDesktopWeb or
// FlagMobileWeb for a desktop or mobile browser (isDesktop and isMobile of
// express-useragent's parse, which the Node userAgent middleware runs), ""
// otherwise.
//
// @param userAgent the request's User-Agent header.
// @return the client flag, or "" when the agent is neither.
func ClientFlag(userAgent string) string {
	if strings.Contains(userAgent, "Outline/") {
		return FlagDesktop
	}
	source := strings.ToLower(strings.TrimSpace(userAgent))
	var d uaDevice
	for _, rules := range [][]uaRule{uaOS, uaPlatform} {
		for _, r := range rules {
			if r.matches(source) {
				d |= r.device
				break
			}
		}
	}

	// testMobile: a mobile OS or "mobile" wins over a desktop OS, and
	// Samsung counts as mobile only without one.
	switch {
	case d&uaMobileOS != 0 || strings.Contains(source, "mobile") || strings.HasPrefix(source, "ios-"):
		return FlagMobileWeb
	case d&uaDesktopOS != 0:
		return FlagDesktopWeb
	case d&uaSamsung != 0:
		return FlagMobileWeb
	}
	return ""
}

// activeInterval is how often lastActiveAt is refreshed, so requests do not
// each write.
const activeInterval = 5 * time.Minute

// touchActive is what the Node auth middleware runs on every authenticated
// request: User.updateActiveAt and Team.updateActiveAt.
func touchActive(e *core.RequestEvent, user, team *core.Record) {
	_ = updateUserActiveAt(e, user, false)
	now := types.NowDateTime()
	_ = touchLastActive(e, team, now, dbx.Params{"updatedAt": now}, false)
}

// updateUserActiveAt is User.updateActiveAt: lastActiveAt and lastActiveIp
// are refreshed (at most every activeInterval unless force), and the client
// flag of the request's User-Agent is set. Like Node's save({ hooks: false })
// it fires no hooks and bumps updatedAt when it writes. It returns the error
// of the lastActiveAt write; a failed flag write is only logged.
func updateUserActiveAt(e *core.RequestEvent, user *core.Record, force bool) error {
	now := types.NowDateTime()
	err := touchLastActive(e, user, now, dbx.Params{"updatedAt": now, "lastActiveIp": reqctx.NormalizeIP(e.RealIP())}, force)

	flag := ClientFlag(e.Request.UserAgent())
	if flag == "" || userFlag(user, flag) {
		return err
	}

	// Only this flag is written, so flags saved since the user was loaded
	// (markMCPUser) are kept. A user deleted since then is left alone.
	res, flagErr := e.App.NonconcurrentDB().NewQuery(`UPDATE {{users}} SET [[updatedAt]] = {:now}, [[flags]] = json_set(
		CASE WHEN json_valid([[flags]]) AND json_type([[flags]]) = 'object' THEN [[flags]] ELSE '{}' END,
		{:path}, 1) WHERE [[id]] = {:id} AND [[deletedAt]] = ''`).
		Bind(dbx.Params{"now": now, "path": "$." + flag, "id": user.Id}).
		Execute()
	if flagErr != nil {
		e.App.Logger().Warn("Could not set the client flag", "id", user.Id, "error", flagErr)
		return err
	}
	if n, nErr := res.RowsAffected(); nErr == nil && n == 0 {
		return err
	}
	var flags map[string]int
	_ = user.UnmarshalJSONField("flags", &flags)
	if flags == nil {
		flags = map[string]int{}
	}
	flags[flag] = 1
	user.Set("flags", flags)
	user.SetRaw("updatedAt", now)
	markSaved(user)
	return err
}

// touchLastActive sets r's lastActiveAt to now, with extra, when it is unset
// or older than activeInterval, or always when force. The interval is
// checked again in the update, so parallel requests write once, and a
// record deleted since it was loaded is not written (a removed user's
// cleared lastActiveIp stays cleared). It is a raw update, which fires no
// hooks and leaves updatedAt alone unless extra sets it. When the row is written, r is updated too, so the request's
// handler sees the new values. A failed write is logged and returned;
// middleware callers ignore it, so it does not fail the request
// (optionalWrite).
func touchLastActive(e *core.RequestEvent, r *core.Record, now types.DateTime, extra dbx.Params, force bool) error {
	since := now.Add(-activeInterval)
	where := dbx.Expression(dbx.HashExp{"id": r.Id, "deletedAt": ""})
	if !force {
		if last := r.GetDateTime("lastActiveAt"); !last.IsZero() && !last.Before(since) {
			return nil
		}
		where = dbx.And(where, dbx.NewExp("[[lastActiveAt]] = '' OR [[lastActiveAt]] < {:since}", dbx.Params{"since": since}))
	}
	params := dbx.Params{"lastActiveAt": now}
	maps.Copy(params, extra)
	res, err := e.App.NonconcurrentDB().Update(r.Collection().Name, params, where).Execute()
	if err != nil {
		e.App.Logger().Warn("Could not update lastActiveAt", "collection", r.Collection().Name, "id", r.Id, "error", err)
		return err
	}

	// No row is written when another request refreshed lastActiveAt since
	// r was loaded, or r was deleted since; r then keeps the values the
	// database still has.
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return nil
	}
	for k, v := range params {
		r.SetRaw(k, v)
	}
	markSaved(r)
	return nil
}

// markSaved makes r's current values its original ones, as Sequelize's save
// does, once a raw update has written them: a later hooked save of r (such
// as teams.delete, which saves the request's workspace) then does not audit
// them as its own changes.
func markSaved(r *core.Record) {
	// PostScan fails only for a record without an id, which no update finds.
	_ = r.PostScan()
}

// uaDevice is what express-useragent's getOS and getPlatform find out about
// a user agent that decides isDesktop and isMobile.
type uaDevice uint8

const (
	uaDesktopOS uaDevice = 1 << iota
	uaMobileOS
	uaSamsung
)

// uaRule is one case of getOS or getPlatform, on the lowercased user agent:
// the first that matches decides. Most are substrings; pattern is set for
// those that need a regular expression.
type uaRule struct {
	contains []string
	pattern  *regexp.Regexp
	device   uaDevice
}

func (r uaRule) matches(source string) bool {
	if r.pattern != nil {
		return r.pattern.MatchString(source)
	}
	for _, s := range r.contains {
		if strings.Contains(source, s) {
			return true
		}
	}
	return false
}

func has(device uaDevice, s ...string) uaRule { return uaRule{contains: s, device: device} }

func re(device uaDevice, pattern string) uaRule {
	return uaRule{pattern: regexp.MustCompile(pattern), device: device}
}

var (
	// uaOS is getOS: Windows, Linux, Chrome OS and OS X are desktops; Windows
	// Phone, iPad, iPhone, Bada and iOS mobiles.
	uaOS = []uaRule{
		re(uaDesktopOS, `windows nt (6\.[0-3]|10\.0|5\.[0-2])`),
		re(uaMobileOS, `windows phone 8\.[01]`),
		has(uaDesktopOS, "linux", "cros"),
		has(0, "wii", "playstation 3", "playstation portable"),
		has(uaDesktopOS, "os x"),
		re(uaMobileOS, `\((ipad|iphone).*os \d+[._]\d+|bada/\d+\.\d+`),
		re(0, `curl/\d+\.\d+\.\d+`),
		has(uaMobileOS, "ios"),
	}

	// uaPlatform is getPlatform.
	uaPlatform = []uaRule{
		has(0, "windows nt"),
		has(uaMobileOS, "windows phone"),
		has(0, "macintosh", "curl", "electron"),
		has(uaMobileOS, "android", "blackberry"),
		has(0, "linux", "wii", "playstation"),
		has(uaMobileOS, "ipad", "ipod", "iphone"),
		has(uaSamsung, "samsung"),
	}
)
