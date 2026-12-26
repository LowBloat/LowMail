package sanitize

import (
	"slices"
	"strings"

	"golang.org/x/net/html"

	"github.com/LowBloat/LowMail/internal/trust"
)

func attr(n *html.Node, name string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val, true
		}
	}
	return "", false
}

func setAttr(n *html.Node, name, value string) {
	if i := slices.IndexFunc(n.Attr, func(a html.Attribute) bool { return a.Key == name }); i >= 0 {
		n.Attr[i].Val = value
		return
	}
	n.Attr = append(n.Attr, html.Attribute{Key: name, Val: value})
}

// inspect judges what is left: tracking pixels are blocked even when remote
// images are allowed, and links whose text names another site are marked.
func (c *cleaner) inspect(root *html.Node, blocked map[*html.Node]string) {
	c.result.LinkMismatches = 0
	shows := make(map[*html.Node]bool)
	for n := root; n != nil; n = following(n, root, true) {
		if style, ok := attr(n, "style"); ok && trust.ShowsText(style) {
			for p := n.Parent; p != nil && !shows[p]; p = p.Parent {
				shows[p] = true
			}
		}
	}
	for n := root; n != nil; n = following(n, root, true) {
		switch n.Data {
		case "img":
			if n.Type == html.ElementNode {
				c.inspectImage(n, blocked[n])
			}
		case "a":
			if href, ok := attr(n, "href"); ok && n.Type == html.ElementNode {
				if shown, ok := trust.LinkMismatch(visibleText(n, shows), href); ok {
					c.result.LinkMismatches++
					setAttr(n, LinkHostAttr, shown)
				}
			}
		}
	}
}

// inspectImage counts an image and blocks it when it is a tracker. original
// is its address when it is blocked already.
func (c *cleaner) inspectImage(n *html.Node, original string) {
	address := original
	if original != "" {
		c.result.BlockedImages++
	} else if address, _ = attr(n, "src"); !isRemote(address) {
		return
	}
	host, _ := trust.HrefHost(address)
	width, _ := attr(n, "width")
	height, _ := attr(n, "height")
	style, _ := attr(n, "style")
	if trust.IsTrackerHost(host) || trust.IsPixel(width, height, style) {
		c.result.Trackers++
		setAttr(n, "src", BlockedImage)
	}
}

// visibleText is the text of an element as the reader sees it: elements
// hidden by their inline style are left out (unless an element inside may
// show again: font-size:0 around text with its own size; shows has the
// elements with one inside). A link inside a link is judged for itself.
func visibleText(root *html.Node, shows map[*html.Node]bool) string {
	var b strings.Builder
	for n := root.FirstChild; n != nil; {
		inside := false
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		} else if n.Data != "style" {
			style, _ := attr(n, "style")
			hidden := trust.HidesText(style)
			_, link := attr(n, "href")
			inside = !link && (hidden == trust.NotHidden || hidden == trust.HiddenUnlessReset && shows[n])
		}
		n = following(n, root, inside)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
