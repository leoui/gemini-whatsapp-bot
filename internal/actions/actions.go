// Package actions parses side-effecting directives emitted by the LLM.
//
// Threat: the original bot executed [SEND_TO:<anyone>:<text>] for ANY sender
// and for ANY text the model produced — including text induced by prompt
// injection inside forwarded messages, images or documents. Any contact could
// make the bot message arbitrary numbers (spam relay / impersonation).
//
// Policy here:
//  1. Only an Owner's request may produce outbound actions.
//  2. The target must resolve to an allowlisted number (no free-form names).
//  3. The message is length-limited and stripped of control characters.
package actions

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/leoui/gemini-whatsapp-bot/internal/authz"
	"github.com/leoui/gemini-whatsapp-bot/internal/config"
)

var sendTo = regexp.MustCompile(`\[SEND_TO:([^:\]]{1,40}):([^\]]{0,1000})\]`)

type SendTo struct {
	Phone, Text string
}

type Result struct {
	Reply    string   // text with all directives removed
	Sends    []SendTo // approved outbound messages
	Rejected int      // directives dropped by policy
}

func Parse(llmText string, role authz.Role, p *authz.Policy) Result {
	r := Result{}
	for _, m := range sendTo.FindAllStringSubmatch(llmText, 5) {
		phone := config.NormalizePhone(m[1])
		if role != authz.RoleOwner || !p.IsAllowedTarget(phone) {
			r.Rejected++
			continue
		}
		r.Sends = append(r.Sends, SendTo{Phone: phone, Text: Sanitize(m[2], 1000)})
	}
	r.Reply = strings.TrimSpace(sendTo.ReplaceAllString(llmText, ""))
	return r
}

// Sanitize removes control/bidi characters and truncates.
func Sanitize(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
	if rs := []rune(s); len(rs) > max {
		s = string(rs[:max])
	}
	return strings.TrimSpace(s)
}
