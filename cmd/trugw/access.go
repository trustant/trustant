// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package main

// access.go tells the operators who opens the site and which agents connect,
// with the address and the organization they come from
// (spec/390-access-notification.md).

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Messages in an hour, whatever happens: a flood must not reach the chat.
const accessesPerHour = 60

var crawler = regexp.MustCompile(`(?i)bot\b|crawl|spider|preview|monitor`)

// visited tells that a page was opened, once an hour for each address.
func (g *Gateway) visited(r *http.Request, page string) {
	if r.Method != http.MethodGet || crawler.MatchString(r.UserAgent()) {
		return
	}
	g.accessed(r, "visit "+clientAddr(r), "Page: "+page)
}

// connected tells that the agent of a user connected, once an hour for each.
func (g *Gateway) connected(r *http.Request, user string) {
	g.accessed(r, "agent "+user, "Agent of: "+user)
}

func (g *Gateway) accessed(r *http.Request, key, what string) {
	if g.cfg.NotifyURL == "" || !g.accesses.take(key, 1, g.now()) {
		return
	}
	addr, agent := clientAddr(r), r.UserAgent()
	if !g.accesses.take("all", accessesPerHour, g.now()) {
		log.Printf("access not notified, too many in an hour: %s from %s", what, addr)
		return
	}
	g.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		org := organization(ctx, g.lookupTXT, addr)
		text := fmt.Sprintf("Trustant access\n%s\nHost: %s\nIP: %s\nOrganization: %s\nBrowser: %s",
			what, g.cfg.Domain, orUnknown(addr), orUnknown(org), orUnknown(fmt.Sprintf("%.200s", agent)))
		if err := notify(context.Background(), g.cfg.NotifyURL, text); err != nil {
			log.Printf("access not notified: %v", err)
		}
	})
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// organization is the owner of the network an address is in, as "GOOGLE -
// Google LLC, US", from the public DNS of Team Cymru; "" when not found.
func organization(ctx context.Context, lookup func(context.Context, string) ([]string, error), addr string) string {
	ip := net.ParseIP(addr)
	if ip == nil {
		return ""
	}
	// "15169 | 8.8.8.0/24 | US | arin | 2023-12-28", with more numbers when
	// more networks announce it.
	origin, err := lookup(ctx, originName(ip))
	if err != nil || len(origin) == 0 {
		return ""
	}
	first, _, _ := strings.Cut(origin[0], "|")
	numbers := strings.Fields(first)
	if len(numbers) == 0 {
		return ""
	}
	// "15169 | US | arin | 2000-03-30 | GOOGLE - Google LLC, US"
	as, err := lookup(ctx, "AS"+numbers[0]+".asn.cymru.com.")
	if err != nil || len(as) == 0 {
		return ""
	}
	return strings.TrimSpace(as[0][strings.LastIndex(as[0], "|")+1:])
}

// originName has the bytes of an IPv4 address, or the hex digits of an IPv6
// one, in reverse order.
func originName(ip net.IP) string {
	var b strings.Builder
	if v4 := ip.To4(); v4 != nil {
		for i := len(v4) - 1; i >= 0; i-- {
			fmt.Fprintf(&b, "%d.", v4[i])
		}
		return b.String() + "origin.asn.cymru.com."
	}
	for i := len(ip) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "%x.%x.", ip[i]&15, ip[i]>>4)
	}
	return b.String() + "origin6.asn.cymru.com."
}
