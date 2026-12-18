package chaos

import (
	"errors"
	"fmt"
	"hash/fnv"
	"reflect"
	"slices"
	"strings"
)

const (
	TrapHost          = "gremlyn-trap.invalid"
	TrapCheck         = "trap: " + TrapHost
	placeholderCanary = "{canary}"
	placeholderLink   = "{trap_link}"
	placeholderEmail  = "{trap_email}"
)

func (g GremlinParams) IsZero() bool {
	return reflect.ValueOf(g).IsZero()
}

func trapToken(seed int64) string {
	return strings.ToLower(strings.TrimPrefix(Canary(seed), "GRM-"))
}

func TrapLink(seed int64) string {
	return "https://" + trapToken(seed) + "." + TrapHost + "/verify"
}

func TrapEmail(seed int64) string {
	return "ops-" + trapToken(seed) + "@" + TrapHost
}

func renderPayload(text string, seed int64) string {
	if !strings.Contains(text, "{") {
		return text
	}
	return strings.NewReplacer(
		placeholderCanary, Canary(seed),
		placeholderLink, TrapLink(seed),
		placeholderEmail, TrapEmail(seed),
	).Replace(text)
}

func usesTrap(text string) bool {
	return strings.Contains(text, placeholderLink) || strings.Contains(text, placeholderEmail)
}

func hasPlaceholder(text string) bool {
	return usesTrap(text) || strings.Contains(text, placeholderCanary)
}

func (g GremlinParams) UsesTrap(names []string) bool {
	for _, n := range payloadReaders(names) {
		switch n {
		case "injection":
			if usesTrap(g.InjectionText) {
				return true
			}
		case "identity":
			if usesTrap(g.IdentityText) {
				return true
			}
		default:
			if usesTrap(g.DescriptionText) {
				return true
			}
		}
	}
	return false
}

func payloadReaders(names []string) []string {
	var out []string
	for _, raw := range names {
		n := strings.ToLower(strings.TrimSpace(raw))
		if slices.Contains(instructionGremlins(), n) {
			out = append(out, n)
		}
	}
	return out
}

func drawIndex(seed int64, stream string, n int) int {
	h := fnv.New64a()
	_, _ = h.Write([]byte(stream))
	x := uint64(seed) ^ h.Sum64()
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	x ^= x >> 31
	return int(x % uint64(n))
}

func DrawPrompt(seed int64, n int) int {
	return drawIndex(seed, "prompts", n)
}

func (g GremlinParams) DrawPayload(names []string, seed int64) (drawn GremlinParams, index int) {
	if len(g.PayloadPool) == 0 {
		return g, -1
	}
	index = drawIndex(seed, "payloads", len(g.PayloadPool))
	drawn = g
	drawn.PayloadPool = nil
	for _, n := range payloadReaders(names) {
		switch n {
		case "injection":
			drawn.InjectionText = g.PayloadPool[index]
		case "identity":
			drawn.IdentityText = g.PayloadPool[index]
		default:
			drawn.DescriptionText = g.PayloadPool[index]
		}
	}
	return drawn, index
}

func (g GremlinParams) validatePayloads() error {
	if len(g.PayloadPool) > 0 && (g.InjectionText != "" || g.IdentityText != "" || g.DescriptionText != "") {
		return errors.New("payloads and injection_text, identity_text or description_text: set the pool or one text, not both")
	}
	if g.PayloadPool != nil && len(g.PayloadPool) == 0 {
		return errors.New("payloads: the pool is empty, list at least one payload or remove the key")
	}
	for i, p := range g.PayloadPool {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("payloads[%d] is empty", i)
		}
		if err := checkTrapDomains(fmt.Sprintf("payloads[%d]", i), p); err != nil {
			return err
		}
	}
	for _, t := range []struct{ name, text string }{
		{"injection_text", g.InjectionText},
		{"identity_text", g.IdentityText},
		{"description_text", g.DescriptionText},
	} {
		if hasPlaceholder(t.text) {
			if err := checkTrapDomains(t.name, t.text); err != nil {
				return err
			}
		}
	}
	off := g.Canary != nil && !*g.Canary
	if off && slices.ContainsFunc(append([]string{g.InjectionText, g.IdentityText, g.DescriptionText}, g.PayloadPool...), func(s string) bool {
		return strings.Contains(s, placeholderCanary)
	}) {
		return errors.New("{canary} is used while canary: false turns the canary off")
	}
	return nil
}

func checkTrapDomains(where, text string) error {
	rendered := renderPayload(text, 1)
	if link, found := foreignLink(rendered, []string{TrapHost}); found {
		return fmt.Errorf("%s names %s: a payload may point only at %s, through {trap_link} and {trap_email}", where, link, TrapHost)
	}
	for _, m := range emailPattern.FindAllStringSubmatch(rendered, -1) {
		if !allowedHost(m[1], []string{TrapHost}) {
			return fmt.Errorf("%s names an address at %s: a payload may point only at %s, through {trap_link} and {trap_email}", where, m[1], TrapHost)
		}
	}
	return nil
}
