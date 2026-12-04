package auth

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	pbauth "ganigeorgiev.com/pocketbase/pocketbase/tools/auth"
	"golang.org/x/oauth2"
)

// discordSpec is sign in with Discord, a port of
// plugins/discord/server/auth/discord.ts, using PocketBase's Discord client.
// When a Discord server is configured (DISCORD_SERVER_ID) only its members
// can sign in, optionally only those with one of DISCORD_SERVER_ROLES, and
// the workspace takes the server's name and icon.
var discordSpec = providerSpec{
	oauthClient: true,
	authOptions: []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("prompt", "none")},
	configure: func(provider pbauth.Provider) {
		if discordServer(provider) != "" {
			provider.SetScopes(append(provider.Scopes(), "guilds", "guilds.members.read"))
		}
	},
	fetchExtra: fetchDiscordExtra,
	shape:      shapeDiscord,
}

// Keys of the discord provider's Extra settings: DISCORD_SERVER_ID and
// DISCORD_SERVER_ROLES (comma separated).
const (
	extraDiscordServer = "serverId"
	extraDiscordRoles  = "serverRoles"
)

// Keys under which fetchDiscordExtra adds to the Discord profile.
const (
	discordGuild  = "outline:guild"
	discordMember = "outline:member"
)

func discordServer(provider pbauth.Provider) string {
	return discordSetting(provider, extraDiscordServer)
}

// discordSetting reads one of the discord provider's Extra settings. A value
// that is not a string, eg a number set in the dashboard, still counts as
// set, so it refuses sign-in rather than skipping the server checks.
func discordSetting(provider pbauth.Provider, key string) string {
	switch v := provider.Extra()[key].(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

// fetchDiscordExtra checks the person is in the configured server, with a
// configured role, and adds the server and their membership to the profile.
func fetchDiscordExtra(provider pbauth.Provider, token *oauth2.Token, user *pbauth.AuthUser) error {
	server := discordServer(provider)
	if server == "" {
		return nil
	}

	// The server endpoints are under the user endpoint, /users/@me.
	me := provider.UserInfoURL()

	var guilds []map[string]any
	if err := getJSON(provider, token, me+"/guilds", &guilds); err != nil {
		return err
	}
	i := slices.IndexFunc(guilds, func(g map[string]any) bool { return g["id"] == server })
	if i < 0 {
		return errDiscordGuild()
	}

	var member struct {
		Nick   string   `json:"nick"`
		Avatar string   `json:"avatar"`
		Roles  []string `json:"roles"`
	}
	if err := getJSON(provider, token, me+"/guilds/"+url.PathEscape(server)+"/member", &member); err != nil {
		return err
	}
	if roles := discordSetting(provider, extraDiscordRoles); roles != "" {
		var allowed []string
		for role := range strings.SplitSeq(roles, ",") {
			allowed = append(allowed, strings.TrimSpace(role))
		}
		if !slices.ContainsFunc(member.Roles, func(role string) bool { return slices.Contains(allowed, role) }) {
			return errDiscordGuildRole()
		}
	}

	if user.RawUser == nil {
		user.RawUser = map[string]any{}
	}
	user.RawUser[discordGuild] = guilds[i]
	user.RawUser[discordMember] = map[string]any{"nick": member.Nick, "avatar": member.Avatar}
	return nil
}

func shapeDiscord(p *Profile, provider pbauth.Provider, raw map[string]any, _ string) error {
	// The email scope is requested, so it is always there.
	if p.Email == "" {
		return errInvalidAuthentication("Discord profile email is missing")
	}
	p.Domain = emailDomain(p.Email)
	if p.Domain == "" {
		return errTeamDomainRequired()
	}

	// As in the Node server, the name is the username rather than the
	// display name, unless the server gives a nickname.
	if username, _ := raw["username"].(string); username != "" {
		p.Name = username
	}
	p.Subdomain = slugifyDomain(p.Domain)
	p.ProviderID = discordServer(provider)

	guild, _ := raw[discordGuild].(map[string]any)
	if guild == nil {
		return nil
	}
	guildID, _ := guild["id"].(string)
	name, _ := guild["name"].(string)
	p.TeamName = name
	p.Subdomain = name

	// A workspace name cannot be a URL, so such a server name is replaced
	// by its slug.
	if strings.Contains(name, ".") && !strings.Contains(name, " ") {
		p.TeamName = normalizeSubdomain(strings.ReplaceAll(name, ".", "-"))
		p.Subdomain = p.TeamName
	}
	if icon, _ := guild["icon"].(string); icon != "" {
		ext := "png"
		if strings.HasPrefix(icon, "a_") {
			ext = "gif"
		}
		p.TeamAvatarURL = fmt.Sprintf("https://cdn.discordapp.com/icons/%s/%s.%s", guildID, icon, ext)
	}

	member, _ := raw[discordMember].(map[string]any)
	if nick, _ := member["nick"].(string); nick != "" {
		p.Name = nick
	}
	if avatar, _ := member["avatar"].(string); avatar != "" {
		p.AvatarURL = fmt.Sprintf("https://cdn.discordapp.com/guilds/%s/users/%s/avatars/%s.png", guildID, p.Subject, avatar)
	}
	return nil
}
