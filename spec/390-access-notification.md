# Gateway: notify the accesses to try.trustant.ai

## Context

The operators are told only when a registration is activated (`NOTIFY_URL`, #373). Wanted: a notification for each access to
try.trustant.ai, with where it comes from: IP address and organization.

## Behaviour

One message in the operators' chat, through the website's notify function (`{"input": "..."}`), for:

- **a visit**: the link `/` (also `/?<starter>`) or the sign-in page `/oauth/authorize`, opened by a browser. Once an hour for each address. `HEAD` requests and crawlers that say so in their user agent do not count;
- **an agent that connects** to `/mcp` with a user's token (`initialize`). Once an hour for each user. Its address is usually that of the agent's provider, not of the person.

The message has: what was opened or the user name, host, IP, organization, browser.

- At most 60 messages an hour in all; those over it are only logged, so that a flood of visits does not reach the chat.
- The IP is the one the sign-up limits use (`clientAddr`): an IPv6 address is cut to its /64 network. `unknown` when the proxies hide it.
- The organization is the owner of the network, from the public DNS of Team Cymru (`origin.asn.cymru.com`, `AS<n>.asn.cymru.com`):
  no account, no key. It is the provider for a home connection. The lookup waits 5 s at most; when it fails the message says `unknown`.
- Everything runs in the background: a slow or failed notification never delays or breaks an access, and is only logged.

## Changes

- `cmd/trugw/access.go` (and its test): new, the limits, the lookup and the message. `pages.go` and `disable.go` call it. It uses `notify` and `NOTIFY_URL` as they are.
- `https://trustant.ai/api/notify` answers 404 (2027-01-02): the address stays `https://trustant.ai/v1/notify`, already in use.
- The privacy page is not changed: it already lists IP address and browser information among what is collected.

## Verification

- `cd cmd/trugw && go test ./...`: one message per address and per user in an hour, crawlers and `HEAD` ignored, the cap, the lookup for IPv4 and IPv6, a failed lookup.
- On the server, after `util/setup-gateway.sh`: open https://try.trustant.ai and read the message in the chat.

## Branch

On top of `issue-386` (PR #387, still open).
