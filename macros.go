// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// urlInText finds http(s) URLs inside plain text bodies (code macros carry
// their payload as text, not anchors).
var urlInText = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)

// macroLinks extracts links from one ac:structured-macro node. Jira macros
// resolve their key/jqlQuery parameter to a jira:// target; every other
// macro (code included) contributes the anchors, Confluence resource links,
// URL parameters, and plain-text URLs found inside it, tagged with the macro
// name. Returned hrefs are already credential-sanitized by the caller path in
// extractLinks' append helper.
func macroLinks(node *html.Node) []extractedLink {
	name := macroName(node)
	switch name {
	case "jira":
		if links := jiraMacroLinks(node); len(links) > 0 {
			return links
		}
	}
	var links []extractedLink
	seen := map[string]struct{}{}
	add := func(link extractedLink) {
		link.macroType = name
		key := link.href + "\x00" + link.text
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		links = append(links, link)
	}
	walkSubtree(node, func(current *html.Node) bool {
		if current == node || current.Type != html.ElementNode {
			return true
		}
		switch current.Data {
		case "a":
			if href := attr(current, "href"); href != "" {
				text := nodeText(current)
				if text == "" {
					text = href
				}
				add(extractedLink{href: href, text: text})
			}
		case "ri:page", "ri:url", "ri:attachment":
			if href := resourceHref(current); href != "" {
				text := nodeText(current)
				if text == "" {
					text = attr(current, "ri:content-title")
				}
				if text == "" {
					text = href
				}
				add(extractedLink{href: href, text: text})
			}
		case "ac:plain-text-body":
			for _, raw := range urlInText.FindAllString(nodeText(current), -1) {
				href := trimURLPunctuation(raw)
				add(extractedLink{href: href, text: href})
			}
		case "ac:parameter":
			paramName := strings.ToLower(attr(current, "ac:name"))
			if paramName == "url" || paramName == "href" || paramName == "link" {
				if value := strings.TrimSpace(nodeText(current)); value != "" {
					add(extractedLink{href: value, text: value})
				}
			}
		}
		return true
	})
	return links
}

// jiraMacroLinks resolves a Jira macro's key or jqlQuery parameter. The key
// form targets jira://<KEY>; the JQL form targets a jira search URL with the
// query fully escaped. Both are work-item links whose anchor text is the
// macro's plaintext (falling back to the key/JQL itself).
func jiraMacroLinks(node *html.Node) []extractedLink {
	if key := strings.TrimSpace(macroParameter(node, "key")); key != "" {
		text := nodeText(node)
		if text == "" {
			text = key
		}
		return []extractedLink{{
			href: "jira://" + key, text: text,
			macroType: "jira", targetKind: "work_item",
		}}
	}
	if jql := strings.TrimSpace(macroParameter(node, "jqlQuery")); jql != "" {
		text := nodeText(node)
		if text == "" {
			text = jql
		}
		return []extractedLink{{
			href: "jira://search?q=" + url.QueryEscape(jql), text: text,
			macroType: "jira", targetKind: "work_item",
		}}
	}
	return nil
}

// macroParameter returns the plaintext of the ac:parameter child with the
// given ac:name (case-insensitive), or "" when absent.
func macroParameter(node *html.Node, name string) string {
	value := ""
	walkSubtree(node, func(current *html.Node) bool {
		if current.Type == html.ElementNode && current.Data == "ac:parameter" &&
			strings.EqualFold(attr(current, "ac:name"), name) {
			value = nodeText(current)
			return false
		}
		return true
	})
	return value
}

// macroName returns the sanitized lowercase ac:name of a structured macro,
// or "" when the attribute is absent (callers then leave macro_type unset).
func macroName(node *html.Node) string {
	name := strings.ToLower(strings.TrimSpace(attr(node, "ac:name")))
	var builder strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			builder.WriteRune(r)
		}
	}
	return strings.Trim(builder.String(), "-_")
}

func trimURLPunctuation(raw string) string {
	return strings.TrimRight(raw, ".,;:!?)]}'\"")
}

// resourceHref builds the emitted target for one ri:* resource node.
func resourceHref(resource *html.Node) string {
	switch resource.Data {
	case "ri:page":
		return pageResourceHref(resource)
	case "ri:attachment":
		if filename := attr(resource, "ri:filename"); filename != "" {
			return "confluence:attachment:" + filename
		}
	case "ri:url":
		return attr(resource, "ri:value")
	}
	return ""
}

// pageResourceHref builds the target for an ri:page node: by content id when
// present, else by space key and content title.
func pageResourceHref(resource *html.Node) string {
	if id := attr(resource, "ri:content-id"); id != "" {
		return "confluence:page:" + id
	}
	title := attr(resource, "ri:content-title")
	spaceKey := attr(resource, "ri:space-key")
	switch {
	case title != "" && spaceKey != "":
		return "confluence:page-title:" + spaceKey + "/" + title
	case title != "":
		return "confluence:page-title:" + title
	case spaceKey != "":
		return "confluence:space:" + spaceKey
	}
	return ""
}

// sanitizeTargetURI strips credentials from a link target: userinfo is
// dropped and sensitive query parameters (tokens, passwords, session ids,
// signatures, and kin) are removed. A target with nothing to strip is
// returned byte-identical, preserving opaque Confluence targets that carry
// spaces in titles.
func sanitizeTargetURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" {
		return trimmed
	}
	if parsed.Host == "" && parsed.User == nil {
		// Opaque target (confluence:page-title:...): only a query string can
		// carry credentials, and opaque targets rarely have one; handle the
		// query generically without re-encoding the opaque part.
		return sanitizeOpaqueQuery(trimmed, parsed)
	}
	query := parsed.Query()
	changed := false
	if parsed.User != nil {
		parsed.User = nil
		changed = true
	}
	for key := range query {
		if isSensitiveQueryKey(key) {
			query.Del(key)
			changed = true
		}
	}
	if parsed.RawQuery != "" || changed {
		parsed.RawQuery = query.Encode()
	}
	if !changed {
		return trimmed
	}
	return parsed.String()
}

func sanitizeOpaqueQuery(raw string, parsed *url.URL) string {
	if parsed.RawQuery == "" {
		return raw
	}
	query := parsed.Query()
	changed := false
	for key := range query {
		if isSensitiveQueryKey(key) {
			query.Del(key)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// isSensitiveQueryKey extends the SDK-shaped sensitive-key pattern with the
// session/cookie/signature spellings providers actually use in links.
func isSensitiveQueryKey(key string) bool {
	if sensitiveQueryKey.MatchString(key) {
		return true
	}
	switch strings.ToLower(key) {
	case "session", "sessionid", "session_id", "jsessionid", "cookie",
		"signature", "sig", "auth", "accesskey", "access_key", "awsaccesskeyid":
		return true
	}
	return false
}

// isEmailLikeAnchor reports whether anchor text is exactly an email-like
// token; such anchors are emitted hash-only so a personal address typed as
// link text never lands in plaintext facts.
func isEmailLikeAnchor(text string) bool {
	if strings.ContainsAny(text, " \t\r\n") {
		return false
	}
	at := strings.Index(text, "@")
	return at > 0 && strings.Contains(text[at+1:], ".")
}
