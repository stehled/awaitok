package catalog

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

var (
	htmlTags = strings.Fields(`a abbr b blockquote br center code div em font h1 h2 h3 h4 h5 h6 hr i img li ol p pre
 s small span strong sub sup table tbody td tfoot th thead tr u ul`)
	htmlVoid       = []string{"br", "hr", "img"}
	htmlAttributes = strings.Fields(`style title dir lang role align valign width height bgcolor color`)
	tagAttributes  = map[string][]string{
		"a":     {"href", "target", "rel"},
		"img":   {"src", "alt"},
		"font":  {"face", "size"},
		"table": {"border", "cellpadding", "cellspacing"},
		"td":    {"colspan", "rowspan"},
		"th":    {"colspan", "rowspan"},
		"ol":    {"start", "type"},
	}
	imageTypes = []string{"image/png", "image/jpeg", "image/gif"}
)

// checkHTML accepts a small static subset and never rewrites it. Silently
// dropping markup would send something other than the operator's file.
func checkHTML(source string) error {
	var open []string
	z := html.NewTokenizer(strings.NewReader(source))
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			if !errors.Is(z.Err(), io.EOF) {
				return z.Err()
			}
			if len(open) > 0 {
				return fmt.Errorf("unclosed <%s>", open[len(open)-1])
			}
			return nil
		}
		token := z.Token()
		switch kind {
		case html.TextToken:
		case html.StartTagToken, html.SelfClosingTagToken:
			if !slices.Contains(htmlTags, token.Data) {
				return fmt.Errorf("HTML tag <%s> is not allowed", token.Data)
			}
			if err := checkAttributes(token); err != nil {
				return err
			}
			// Browsers ignore a self-closing slash on anything but void elements.
			if !slices.Contains(htmlVoid, token.Data) {
				open = append(open, token.Data)
			}
		case html.EndTagToken:
			if len(open) == 0 || open[len(open)-1] != token.Data {
				return fmt.Errorf("unexpected </%s>", token.Data)
			}
			open = open[:len(open)-1]
		default:
			return errors.New("HTML comments and document types are not allowed")
		}
	}
}

func checkAttributes(token html.Token) error {
	image := false
	for _, attribute := range token.Attr {
		name := attribute.Key
		fail := func(reason string) error { return fmt.Errorf("<%s %s>: %s", token.Data, name, reason) }
		if !slices.Contains(htmlAttributes, name) && !slices.Contains(tagAttributes[token.Data], name) {
			return fail("attribute is not allowed")
		}
		switch name {
		case "style":
			// Any of these can load a resource or hide such a request.
			style := strings.ToLower(attribute.Val)
			for _, part := range []string{"\\", "@", "url", "image", "src", "expression", "behavior", "binding"} {
				if strings.Contains(style, part) {
					return fail("only static styles without resources are allowed")
				}
			}
		case "href":
			u, err := url.Parse(attribute.Val)
			if err != nil || !slices.Contains([]string{"https", "http", "mailto", "tel"}, u.Scheme) {
				return fail("expected an http, https, mailto or tel link")
			}
		case "src":
			if err := checkImage(attribute.Val); err != nil {
				return fail(err.Error())
			}
			image = true
		}
	}
	if token.Data == "img" && !image {
		return errors.New("<img> needs an embedded src")
	}
	return nil
}

func checkImage(source string) error {
	kind, encoded, ok := strings.Cut(strings.TrimPrefix(source, "data:"), ";base64,")
	if !ok || !strings.HasPrefix(source, "data:") || !slices.Contains(imageTypes, kind) {
		return errors.New("expected an embedded data: image in PNG, JPEG or GIF format")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || strings.ContainsAny(encoded, "\r\n") {
		return errors.New("invalid base64 image")
	}
	if http.DetectContentType(raw) != kind {
		return errors.New("image content does not match its type")
	}
	return nil
}
