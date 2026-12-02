package auth

import (
	"slices"
	"strings"
)

// Passkey names, a port of generatePasskeyName in shared/utils/passkeys.ts.

const aaguidChromiumBrowser = "b5397666-4885-aa6b-cebf-e52262a439a2"

// passkeyBrands names authenticators by AAGUID (PasskeyBrandNames).
var passkeyBrands = map[string]string{
	"a11a5faa-9f32-4b8c-8c5d-2f7d13e8c942": "AliasVault",
	"ea9b8d66-4d01-1d21-3ce4-b6b48cb575d4": "Google Password Manager",
	"adce0002-35bc-c60a-648b-0b25f1f05503": "Chrome on Mac",
	"08987058-cadc-4b81-b6e1-30de50dcbe96": "Windows Hello",
	"9ddd1817-af5a-4672-a2b9-3e3dd95000a9": "Windows Hello",
	"6028b017-b1d4-4c02-b4b3-afcdafc96bb2": "Windows Hello",
	"dd4ec289-e01d-41c9-bb89-70fa845d4bf2": "iCloud Keychain (Managed)",
	"531126d6-e717-415c-9320-3d9aa6981239": "Dashlane",
	"bada5566-a7aa-401f-bd96-45619a55120d": "1Password",
	"b84e4048-15dc-4dd0-8640-f4f60813c8af": "NordPass",
	"0ea242b4-43c4-4a1b-8b17-dd6d0b6baec6": "Keeper",
	"891494da-2c90-4d31-a9cd-4eab0aed1309": "Sésame",
	"f3809540-7f14-49c1-a8b3-8f813b225541": "Enpass",
	aaguidChromiumBrowser:                  "Chromium Browser",
	"771b48fd-d3d4-4f74-9232-fc157ab0507a": "Edge on Mac",
	"39a5647e-1853-446c-a1f6-a79bae9f5bc7": "IDmelon",
	"d548826e-79b4-db40-a3d8-11116f7e8349": "Bitwarden",
	"fbfc3007-154e-4ecc-8c0b-6e020557d7bd": "Apple Passwords",
	"53414d53-554e-4700-0000-000000000000": "Samsung Pass",
	"66a0ccb3-bd6a-191f-ee06-e375c50b9846": "Thales Bio iOS SDK",
	"8836336a-f590-0921-301d-46427531eee6": "Thales Bio Android SDK",
	"cd69adb5-3c7a-deb9-3177-6800ea6cb72a": "Thales PIN Android SDK",
	"17290f1e-c212-34d0-1423-365d729f09d9": "Thales PIN iOS SDK",
	"50726f74-6f6e-5061-7373-50726f746f6e": "Proton Pass",
	"fdb141b2-5d84-443e-8a35-4698c205a502": "KeePassXC",
	"eaecdef2-1c31-5634-8639-f1cbd9c00a08": "KeePassDX",
	"cc45f64e-52a2-451b-831a-4edd8022a202": "ToothPic Passkey Provider",
	"bfc748bb-3429-4faa-b9f9-7cfa9f3b76d0": "iPasswords",
	"b35a26b2-8f6e-4697-ab1d-d44db4da28c6": "Zoho Vault",
	"b78a0a55-6ef8-d246-a042-ba0f6d55050c": "LastPass",
	"de503f9c-21a4-4f76-b4b7-558eb55c6f89": "Devolutions",
	"22248c4c-7a12-46e2-9a41-44291b373a4d": "LogMeOnce",
	"a10c6dd9-465e-4226-8198-c7c44b91c555": "Kaspersky Password Manager",
	"d350af52-0351-4ba2-acd3-dfeeadc3f764": "pwSafe",
	"d3452668-01fd-4c12-926c-83a4204853aa": "Microsoft Password Manager",
	"6d212b28-a2c1-4638-b375-5932070f62e9": "initial",
	"d49b2120-b865-4191-8cea-be84a52b0485": "Heimlane Vault",
}

// platformAuthenticators are built into the OS or Chromium, so the desktop
// app can use them.
var platformAuthenticators = map[string]bool{
	aaguidChromiumBrowser:                  true,
	"08987058-cadc-4b81-b6e1-30de50dcbe96": true,
	"9ddd1817-af5a-4672-a2b9-3e3dd95000a9": true,
	"6028b017-b1d4-4c02-b4b3-afcdafc96bb2": true,
}

// passkeyName is a friendly name from the AAGUID, user agent and transports.
func passkeyName(aaguid, userAgent string, transports []string) string {
	ua := parseUserAgent(userAgent)
	if platformAuthenticators[aaguid] && strings.Contains(strings.ToLower(userAgent), "electron/") &&
		(ua.os == "macOS" || ua.os == "Windows") {
		return ua.os + " App"
	}
	if brand, ok := passkeyBrands[aaguid]; ok {
		return brand
	}
	kind := authenticatorType(transports)
	if userAgent == "" {
		if kind == "" {
			return "Passkey"
		}
		return kind
	}

	var parts []string
	if ua.device != "" {
		parts = append(parts, ua.device)
	} else {
		if ua.browser != "" {
			parts = append(parts, ua.browser)
		}
		if ua.os != "" {
			parts = append(parts, "on "+ua.os)
		}
	}
	if kind != "" {
		parts = append(parts, "("+kind+")")
	}
	if len(parts) == 0 {
		return "Passkey"
	}
	return strings.Join(parts, " ")
}

type userAgentInfo struct{ browser, os, device string }

func parseUserAgent(userAgent string) userAgentInfo {
	ua := strings.ToLower(userAgent)
	var r userAgentInfo
	switch {
	case strings.Contains(ua, "edg/"), strings.Contains(ua, "edga/"), strings.Contains(ua, "edgios/"):
		r.browser = "Edge"
	case strings.Contains(ua, "opr/"), strings.Contains(ua, "opera"):
		r.browser = "Opera"
	case strings.Contains(ua, "chrome") && !strings.Contains(ua, "edg"):
		r.browser = "Chrome"
	case strings.Contains(ua, "safari") && !strings.Contains(ua, "chrome"):
		r.browser = "Safari"
	case strings.Contains(ua, "firefox"):
		r.browser = "Firefox"
	}
	switch {
	case strings.Contains(ua, "windows"):
		r.os = "Windows"
	case strings.Contains(ua, "iphone"):
		r.os, r.device = "iOS", "iPhone"
	case strings.Contains(ua, "ipad"):
		r.os, r.device = "iOS", "iPad"
	case strings.Contains(ua, "mac os x"), strings.Contains(ua, "macos"):
		r.os = "macOS"
	case strings.Contains(ua, "android"):
		r.os, r.device = "Android", "Android Tablet"
		if strings.Contains(ua, "mobile") {
			r.device = "Android Phone"
		}
	case strings.Contains(ua, "linux"):
		r.os = "Linux"
	case strings.Contains(ua, "cros"):
		r.os = "Chrome OS"
	}
	return r
}

// authenticatorType is a hint from the transports: a security key or a
// phone. Platform authenticators ("internal") get none.
func authenticatorType(transports []string) string {
	has := func(t string) bool { return slices.Contains(transports, t) }
	switch {
	case len(transports) == 0, has("internal"):
		return ""
	case has("usb"), has("nfc"), has("ble"):
		return "Security Key"
	case has("hybrid"):
		return "Phone"
	}
	return ""
}
