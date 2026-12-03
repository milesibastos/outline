package mail

import (
	"encoding/json"
	"html"
	"strconv"
	"strings"
)

// HTML is markup that is safe to put in an email: a port of the React
// elements the Node templates render with renderToStaticMarkup. Text
// becomes HTML only through Text, so a value from a record is always
// escaped; untyped string constants convert implicitly, for literal markup
// and punctuation.
type HTML string

// Text escapes s, as React escapes a string child.
func Text(s string) HTML { return HTML(html.EscapeString(s)) }

// Join concatenates markup, like a JSX fragment.
func Join(parts ...HTML) HTML {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(string(p))
	}
	return HTML(b.String())
}

// element renders <tag attrs>children</tag>. attrs are name, value pairs;
// pairs with an empty value are left out, as React leaves out undefined
// props.
func element(tag string, attrs []string, children ...HTML) HTML {
	var b strings.Builder
	b.WriteString("<" + tag)
	for i := 0; i+1 < len(attrs); i += 2 {
		if attrs[i+1] != "" {
			b.WriteString(" " + attrs[i] + `="` + html.EscapeString(attrs[i+1]) + `"`)
		}
	}
	b.WriteString(">")
	for _, c := range children {
		b.WriteString(string(c))
	}
	b.WriteString("</" + tag + ">")
	return HTML(b.String())
}

// P is a paragraph.
func P(children ...HTML) HTML { return element("p", nil, children...) }

// Strong is bold text.
func Strong(children ...HTML) HTML { return element("strong", nil, children...) }

// Em is emphasized text.
func Em(children ...HTML) HTML { return element("em", nil, children...) }

// A is a link.
func A(href string, children ...HTML) HTML { return element("a", []string{"href", href}, children...) }

// Heading is components/Heading.tsx.
func Heading(children ...HTML) HTML {
	return P(element("span", []string{"style", "font-weight:500;font-size:18px"}, children...))
}

// Button is components/Button.tsx: a link styled as a button.
func Button(href string, children ...HTML) HTML {
	return element("a", []string{
		"href", href,
		"style", "display:inline-block;padding:10px 20px;color:#FFFFFF;background:#000000;border:1px solid #000;border-radius:4px;font-weight:500;text-decoration:none;cursor:pointer",
		"class", "email-button",
	}, children...)
}

// Diff is components/Diff.tsx around rendered document content: html is
// the content's HTML from the sidecar, put in as it is.
func Diff(html string) HTML {
	return element("div", []string{
		"style", "border:1.5px solid hsl(212 31% 95% / 1);border-radius:4px;padding:.75em 1em;color:#111319;display:block;text-decoration:none;width:100%",
		"class", "content-diff",
	}, element("div", nil, HTML(html)))
}

// CopyableCode is components/CopyableCode.tsx.
func CopyableCode(code string) HTML {
	return element("pre", []string{
		"style", "font-family:monospace;font-size:20px;display:inline-block;padding:10px 20px;color:#111319;background:#F9FBFC;font-weight:500;border-radius:2px;letter-spacing:0.1em",
	}, Text(code))
}

// table is components/Table.tsx: a layout table without the spacing email
// clients add.
func table(attrs []string, children ...HTML) HTML {
	return element("table", append([]string{"role", "presentation", "border", "0", "cellSpacing", "0", "cellPadding", "0"}, attrs...), children...)
}

// row is <tbody><tr><td attrs>children</td></tr></tbody>.
func row(attrs []string, children ...HTML) HTML {
	return element("tbody", nil, element("tr", nil, element("td", attrs, children...)))
}

// EmptySpace is components/EmptySpace.tsx: vertical space of height pixels.
func EmptySpace(height int) HTML {
	h := strconv.Itoa(height) + "px"
	return table([]string{"width", "100%"}, row([]string{
		"width", "100%",
		"height", h,
		"style", "line-height:" + h + ";font-size:1px;mso-line-height-rule:exactly",
	}, "&nbsp;"))
}

const (
	slate = "#66778F"

	// bg is the email's background color.
	bg = "#FFFFFF"
)

// body is components/Body.tsx, with the notice shown above the content.
func body(notice string, children ...HTML) HTML {
	parts := []HTML{EmptySpace(10)}
	if notice != "" {
		parts = append(parts, element("p", []string{"style", "color:" + slate + ";font-size:14px"}, Text(notice)))
	}
	parts = append(parts, children...)
	parts = append(parts, EmptySpace(40))
	return table([]string{"width", "100%"}, row(nil, parts...))
}

// header is components/Header.tsx: the logo, attached to the email unless
// cloud hosted.
func header(cfg Config) HTML {
	src := "cid:" + logoContentID
	if cfg.CloudHosted {
		src = cfg.cdnURL() + "/email/header-logo.png"
	}
	logo := HTML(`<img alt="` + html.EscapeString(cfg.AppName) + `" src="` + html.EscapeString(src) + `" height="48" width="48"/>`)
	return table([]string{"width", "100%"}, row(nil, EmptySpace(40), logo))
}

// footerLink is Link in components/Footer.tsx.
func footerLink(dir, href string, children ...HTML) HTML {
	margin := "margin-right"
	if dir == "rtl" {
		margin = "margin-left"
	}
	return element("a", []string{"href", href, "style", "color:" + slate + ";font-weight:500;text-decoration:none;" + margin + ":10px"}, children...)
}

// twitterURL is UrlHelper.twitter.
const twitterURL = "https://twitter.com/getoutline"

// footer is components/Footer.tsx, with links as its children.
func footer(cfg Config, dir string, links []Action, unsubscribeURL, unsubscribeText string) HTML {
	const linkStyle = "padding:0;color:" + slate + ";font-size:14px"
	rows := []HTML{element("tr", nil, element("td", []string{"style", "padding:20px 0;border-top:1px solid #E8EBED;color:" + slate + ";font-size:14px"},
		footerLink(dir, cfg.URL, Text(cfg.AppName)),
		element("a", []string{"href", twitterURL, "style", "color:" + slate + ";text-decoration:none;margin:0 10px"}, "Twitter"),
	))}
	if len(links) > 0 {
		children := make([]HTML, len(links))
		for i, l := range links {
			children[i] = footerLink(dir, l.URL, Text(l.Name))
		}
		rows = append(rows, element("tr", nil, element("td", []string{"style", linkStyle}, children...)))
	}
	if unsubscribeURL != "" {
		rows = append(rows, element("tr", nil, element("td", []string{"style", linkStyle}, footerLink(dir, unsubscribeURL, Text(unsubscribeText)))))
	}
	return table([]string{"width", "100%"}, element("tbody", nil, rows...))
}

// Action is the goToAction of components/EmailLayout.tsx: a link that
// mail clients show as a button next to the message.
type Action struct {
	URL  string
	Name string
}

// layout is components/EmailLayout.tsx.
func layout(dir, previewText string, goTo *Action, children ...HTML) HTML {
	var markup HTML
	if goTo != nil {
		// encoding/json escapes <, > and &, so the markup cannot end the
		// script element.
		data, _ := json.Marshal(map[string]any{
			"@context":        "http://schema.org",
			"@type":           "EmailMessage",
			"potentialAction": map[string]any{"@type": "ViewAction", "url": goTo.URL, "name": goTo.Name},
		})
		markup = HTML(`<script type="application/ld+json">` + string(data) + `</script>`)
	}
	align := "left"
	if dir == "rtl" {
		align = "right"
	}
	return Join(markup, table([]string{
		"bgcolor", bg,
		"id", "__bodyTable__",
		"width", "100%",
		"style", "-webkit-font-smoothing:antialiased;width:100% !important;background:" + bg + ";-webkit-text-size-adjust:none;margin:0;padding:0;min-width:100%",
	}, element("tr", nil, element("td", []string{"align", "center"},
		element("span", []string{"style", "display:none !important;color:" + bg + ";margin:0;padding:0;font-size:1px;line-height:1px"}, Text(previewText)),
		table([]string{"width", "550"}, row([]string{"align", align}, children...)),
	))))
}

// baseStyles is baseStyles in components/EmailLayout.tsx, the theme's font
// family minified.
const baseStyles = "#__bodyTable__{font-family:-apple-system,BlinkMacSystemFont,Inter,'Segoe UI',Roboto,Oxygen,sans-serif;font-size:16px;line-height:1.5}@media (prefers-color-scheme:dark){.email-button{background:#fff!important;color:#000!important}}"

// document is Mailer.template in server/emails/mailer.tsx, a slightly
// modified form of https://github.com/revivek/oy/blob/master/src/utils/HTML4.js.
func document(title, lang, dir string, bodyContent HTML) string {
	langAttr := ""
	if lang != "" {
		langAttr = `lang="` + html.EscapeString(lang) + `"`
	}
	return `
    <!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Strict//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-strict.dtd">
    <html
      ` + langAttr + `
      dir="` + dir + `"
      xmlns="http://www.w3.org/1999/xhtml"
      xmlns:v="urn:schemas-microsoft-com:vml"
      xmlns:o="urn:schemas-microsoft-com:office:office">
      <head>
        <meta http-equiv="Content-Type" content="text/html; charset=utf-8" />
        <meta http-equiv="X-UA-Compatible" content="IE=edge" />
        <meta name="viewport" content="width=device-width"/>

        <title>` + html.EscapeString(title) + `</title>

        <style type="text/css">
          ` + baseStyles + `

          #__bodyTable__ {
            margin: 0;
            padding: 0;
            width: 100% !important;
          }
        </style>

        <!--[if gte mso 9]>
          <xml>
            <o:OfficeDocumentSettings>
              <o:AllowPNG/>
              <o:PixelsPerInch>96</o:PixelsPerInch>
            </o:OfficeDocumentSettings>
          </xml>
        <![endif]-->
      </head>
      <body bgcolor="` + bg + `" width="100%" style="-webkit-font-smoothing: antialiased; width:100% !important; background:` + bg + `;-webkit-text-size-adjust:none; margin:0; padding:0; min-width:100%; direction: ` + dir + `;">
        ` + string(bodyContent) + `
      </body>
    </html>
  `
}
