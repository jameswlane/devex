package redact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/redact"
)

var _ = Describe("Values", func() {
	DescribeTable("redacts overlapping sensitive values from strings",
		func(text string, values []string, expected string) {
			Expect(redact.Values(text, values)).To(Equal(expected))
		},
		Entry("overlapping answers of equal length", "abcdefgh", []string{"abcdef", "cdefgh"}, "[REDACTED]"),
		Entry("overlapping answers of equal length in reversed order", "abcdefgh", []string{"cdefgh", "abcdef"}, "[REDACTED]"),
		Entry("overlapping answers of different lengths with shorter first", "abcdefgh", []string{"abc", "bcdefgh"}, "[REDACTED]"),
		Entry("overlapping answers of different lengths with shorter last", "abcdefgh", []string{"abcdefg", "fgh"}, "[REDACTED]"),
		Entry("keeps surrounding text around overlapping answers", "prefix abcdefgh suffix", []string{"abcdef", "cdefgh"}, "prefix [REDACTED] suffix"),
		Entry("value nested in a longer one", "4821", []string{"1", "4821"}, "[REDACTED]"),
		Entry("value nested at the start of a longer one", "4821", []string{"48", "4821"}, "[REDACTED]"),
		Entry("self-overlapping value", "ababa", []string{"aba"}, "[REDACTED]"),
		Entry("touching matches stay separate", "abab", []string{"ab"}, "[REDACTED][REDACTED]"),
		Entry("no match returns text unchanged", "nothing secret here", []string{"abcdef", "cdefgh"}, "nothing secret here"),
		Entry("empty values are skipped", "hello secret", []string{"", "secret", ""}, "hello [REDACTED]"),
		Entry("only empty values leaves text unchanged", "hello", []string{""}, "hello"),
	)

	DescribeTable("redacts escaped and path-cleaned forms without blanking ordinary text",
		func(text string, values []string, expected string) {
			Expect(redact.Values(text, values)).To(Equal(expected))
		},
		Entry("double quote escaped by %q", `unsupported flag --S3c\"r3t`, []string{`S3c"r3t`}, `unsupported flag --[REDACTED]`),
		Entry("quote and backslash escaped by %q", `unsupported flag --S3c\"r3t\\Tok`, []string{`S3c"r3t\Tok`}, `unsupported flag --[REDACTED]`),
		Entry("backslash escaped by %q", `bad path: a\\secret`, []string{`a\secret`}, `bad path: [REDACTED]`),
		Entry("double slash cleaned in path", "lstat "+filepath.FromSlash("/tmp/block/se/cret/f")+": not a directory", []string{"se//cret"}, "lstat "+filepath.FromSlash("/tmp/block/[REDACTED]/f")+": not a directory"),
		Entry("dot segment cleaned in path", "open "+filepath.FromSlash("/tmp/a/secret/f"), []string{"a/./secret"}, "open "+filepath.FromSlash("/tmp/[REDACTED]/f")),
		Entry("parent segment cleaned in path", "open "+filepath.FromSlash("/tmp/secret/f"), []string{"a/../secret"}, "open "+filepath.FromSlash("/tmp/[REDACTED]/f")),
		Entry("leading parent segments dropped", "open "+filepath.FromSlash("/tmp/secret/f"), []string{"../../secret"}, "open "+filepath.FromSlash("/tmp/[REDACTED]/f")),
		Entry("trailing slash cleaned in path", "open "+filepath.FromSlash("/tmp/secret"), []string{"secret/"}, "open "+filepath.FromSlash("/tmp/[REDACTED]")),
		Entry("short cleaned form from .. matches in path", "open "+filepath.FromSlash("/tmp/b/f"), []string{"a/../b"}, "open "+filepath.FromSlash("/tmp/[REDACTED]/f")),
		Entry("short cleaned form from trailing slash matches in path", "open "+filepath.FromSlash("/tmp/x"), []string{"x/"}, "open "+filepath.FromSlash("/tmp/[REDACTED]")),
		Entry("short cleaned form starting with separator matches in path", "open "+filepath.FromSlash("/a"), []string{"/a/"}, "open [REDACTED]"),
		Entry("short cleaned form starting with separator matches inside longer path", "open "+filepath.FromSlash("/tmp/a"), []string{"/a/"}, "open "+filepath.FromSlash("/tmp[REDACTED]")),
		Entry("short cleaned form matches at start of text before separator", filepath.FromSlash("b/f"), []string{"a/../b"}, filepath.FromSlash("[REDACTED]/f")),
		Entry("one value inside another merges to one placeholder", "token=supersecret!", []string{"sec", "supersecret"}, "token=[REDACTED]!"),
		Entry("value inside an existing placeholder", "failed: E [REDACTED]", []string{"E", "ACT"}, "failed: [REDACTED] [REDACTED]"),
		Entry("newline escaped by %q", `err: "line1\nline2"`, []string{"line1\nline2"}, `err: "[REDACTED]"`),
		Entry("HTML characters escaped by json.Marshal", `{"v":"a\u003cb\u0026c\u003ed"}`, []string{"a<b&c>d"}, `{"v":"[REDACTED]"}`),
		Entry("non-ASCII value", `err: "pässwörd"`, []string{"pässwörd"}, `err: "[REDACTED]"`),
		Entry("short cleaned form as the whole path in an error", "open w9q: permission denied", []string{"./w9q"}, "open [REDACTED]: permission denied"),
		Entry("non-ASCII value escaped to ASCII", `err: "p\u00e4ssw\u00f6rd"`, []string{"pässwörd"}, `err: "[REDACTED]"`),
		Entry("ordinary text untouched when cleaned form is dot (a/..)", "version 1.2.3 ok", []string{"a/.."}, "version 1.2.3 ok"),
		Entry("ordinary text untouched when cleaned form is separator (/a/..)", "/usr/local/bin", []string{"/a/.."}, "/usr/local/bin"),
		Entry("ordinary text untouched for short cleaned form from a/../b", "about enabled=true", []string{"a/../b"}, "about enabled=true"),
		Entry("ordinary text untouched for short cleaned form from x/", "exit code=0 example", []string{"x/"}, "exit code=0 example"),
		Entry("ordinary text untouched for short cleaned form from ./true", "enabled=true and true", []string{"./true"}, "enabled=true and true"),
		Entry("short cleaned form from ./true still redacted in path", "open "+filepath.FromSlash("/tmp/true/f"), []string{"./true"}, "open "+filepath.FromSlash("/tmp/[REDACTED]/f")),
		Entry("short cleaned form /a/ does not match /about", "open "+filepath.FromSlash("/tmp/about"), []string{"/a/"}, "open "+filepath.FromSlash("/tmp/about")),
	)
})

var _ = Describe("Pattern", func() {
	labelled := regexp.MustCompile(`(?i)(password=)[^\s,;]+`)
	bearer := regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s,;]+`)
	plainURL := regexp.MustCompile(`https://[^\s]+`)

	It("redacts an error's text and keeps its identity", func() {
		r := redact.New([]string{"supersecret"})
		err := r.Error(fmt.Errorf("open supersecret: %w", os.ErrNotExist))
		Expect(err).To(MatchError("open [REDACTED]: file does not exist"))
		Expect(err).To(MatchError(os.ErrNotExist))
		Expect(r.Error(nil)).To(BeNil())
		Expect(r.Error(os.ErrNotExist)).To(BeIdenticalTo(os.ErrNotExist))
	})

	DescribeTable("replaces pattern matches and widens across overlapping known values",
		func(text string, pattern *regexp.Regexp, replacement string, values []string, expected string) {
			Expect(redact.Pattern(text, pattern, replacement, values)).To(Equal(expected))
		},
		Entry("no known values matches ReplaceAllString",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", nil,
			labelled.ReplaceAllString("login failed: password=abc,defgh", "${1}[REDACTED]"),
		),
		Entry("value running past the match",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"abc,defgh"},
			"login failed: password=[REDACTED]",
		),
		Entry("value starting before the match",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"=abc"},
			"login failed: password[REDACTED],defgh",
		),
		Entry("two values chained past the match",
			"login failed: password=abc,defgh,ijkl", labelled, "${1}[REDACTED]", []string{"bc,def", "efgh,ijkl"},
			"login failed: password=[REDACTED]",
		),
		Entry("one-character value inside the label does not break the label",
			"login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"a", "abc,defgh"},
			"login failed: password=[REDACTED]",
		),
		Entry("value elsewhere in the text is left alone",
			"secret=other login failed: password=abc,defgh", labelled, "${1}[REDACTED]", []string{"other", "abc,defgh"},
			"secret=other login failed: password=[REDACTED]",
		),
		Entry("two matches in one text",
			"password=abc,def and password=ghi;jkl", labelled, "${1}[REDACTED]", []string{"abc,def", "ghi;jkl"},
			"password=[REDACTED] and password=[REDACTED]",
		),
		Entry("pattern without a capture group",
			"GET https://example.org/a tail", plainURL, "[REDACTED_URL]", []string{"/a tail"},
			"GET [REDACTED_URL]",
		),
		Entry("pattern with capture group replaced as a whole when replacement omits ${1}",
			"Bearer abc,defgh", bearer, "[REDACTED_AUTH]", []string{"abc,defgh"},
			"[REDACTED_AUTH]",
		),
		Entry("pattern with capture group and no values matches ReplaceAllString",
			"Bearer bearer-secret", bearer, "[REDACTED_AUTH]", nil,
			bearer.ReplaceAllString("Bearer bearer-secret", "[REDACTED_AUTH]"),
		),
	)
})

var _ = Describe("Redactor.Writer", func() {
	DescribeTable("matches Redact over every 2-way split and byte-by-byte",
		func(text string, values []string) {
			r := redact.New(values)
			expected := r.Redact(text)

			// Byte-by-byte
			var byteOut bytes.Buffer
			bw := r.Writer(&byteOut)
			for i := 0; i < len(text); i++ {
				n, err := bw.Write([]byte{text[i]})
				Expect(err).NotTo(HaveOccurred())
				Expect(n).To(Equal(1))
			}
			Expect(bw.Close()).To(Succeed())
			Expect(byteOut.String()).To(Equal(expected), "byte-by-byte mismatch")

			// Every single split position
			for split := 0; split <= len(text); split++ {
				var out bytes.Buffer
				w := r.Writer(&out)
				n1, err := w.Write([]byte(text[:split]))
				Expect(err).NotTo(HaveOccurred())
				Expect(n1).To(Equal(split))
				n2, err := w.Write([]byte(text[split:]))
				Expect(err).NotTo(HaveOccurred())
				Expect(n2).To(Equal(len(text) - split))
				Expect(w.Close()).To(Succeed())
				Expect(out.String()).To(Equal(expected), "mismatch at split=%d", split)
			}
		},
		Entry("simple secret", "prefix supersecret suffix", []string{"supersecret"}),
		Entry("overlapping secrets", "prefix abcdefgh suffix", []string{"abcdef", "cdefgh"}),
		Entry("bridged touching secrets (bridge succeeds)", "abcde", []string{"ab", "bcde", "cd"}),
		Entry("bridged touching secrets (bridge fails)", "abcdx", []string{"ab", "bcde", "cd"}),
		Entry("nested bridge fails", "abcdex", []string{"ab", "bcdef", "de"}),
		Entry("nested bridge succeeds", "abcdef", []string{"ab", "bcdef", "de"}),
		Entry("touching matches stay separate", "abab", []string{"ab"}),
		Entry("self-overlapping aba", "ababa", []string{"aba"}),
		Entry("self-overlapping run of a's", "aaaaaaaaaa", []string{"aa"}),
		Entry("short path form in path", "open "+filepath.FromSlash("/tmp/b/f")+" about", []string{"a/../b"}),
		Entry("short path form as the whole path", "open w9q: denied w9q", []string{"./w9q"}),
		Entry("short path form at end of stream", "open "+filepath.FromSlash("/tmp/b"), []string{"a/../b"}),
		Entry("short path form with trailing slash", "open "+filepath.FromSlash("/tmp/x/f")+" exit", []string{"x/"}),
		Entry("short path form ./true mixed with enabled=true", "enabled=true open "+filepath.FromSlash("/tmp/true/f"), []string{"./true"}),
		Entry("short path form after redacted word keeps original prev byte", "foob"+filepath.FromSlash("/x"), []string{"foo", "a/../b"}),
		Entry("escaped quote and backslash", `unsupported flag --S3c\"r3t\\Tok done`, []string{`S3c"r3t\Tok`}),
		Entry("double slash cleaned", "lstat "+filepath.FromSlash("/tmp/se/cret/f")+": not a directory", []string{"se//cret"}),
		Entry("HTML json escaped", `{"k":"a\u003cb\u0026c\u003ed"}`, []string{"a<b&c>d"}),
		Entry("non-ASCII secret", "hello pässwörd world", []string{"pässwörd"}),
		Entry("no values", "plain text", nil),
	)

	It("flushes prompts without a newline immediately and does not close the underlying writer", func() {
		r := redact.New([]string{"supersecret"})
		var closed bool
		dst := &trackingWriter{onClose: func() { closed = true }}
		w := r.Writer(dst)

		n, err := w.Write([]byte("Password: "))
		Expect(err).NotTo(HaveOccurred())
		Expect(n).To(Equal(len("Password: ")))
		Expect(dst.buf.String()).To(Equal("Password: "))

		// Holds back only the minimal matching prefix.
		_, err = w.Write([]byte("sup"))
		Expect(err).NotTo(HaveOccurred())
		Expect(dst.buf.String()).To(Equal("Password: "))

		_, err = w.Write([]byte("ersecret!"))
		Expect(err).NotTo(HaveOccurred())
		Expect(dst.buf.String()).To(Equal("Password: [REDACTED]!"))

		Expect(w.Close()).To(Succeed())
		Expect(closed).To(BeFalse())
	})

	It("handles long self-overlapping output without unbounded growth", func() {
		r := redact.New([]string{"aaa"})
		var out bytes.Buffer
		w := r.Writer(&out)
		chunk := []byte(strings.Repeat("a", 1024))
		for i := 0; i < 100; i++ {
			n, err := w.Write(chunk)
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(Equal(len(chunk)))
		}
		Expect(w.Close()).To(Succeed())
		Expect(out.String()).To(Equal("[REDACTED]"))
	})

	It("is safe for concurrent writes", func() {
		r := redact.New([]string{"secret-token"})
		var out bytes.Buffer
		w := r.Writer(&out)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					_, err := w.Write([]byte("line secret-token\n"))
					Expect(err).NotTo(HaveOccurred())
				}
			}()
		}
		wg.Wait()
		Expect(w.Close()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring("secret-token"))
		Expect(strings.Count(out.String(), "[REDACTED]")).To(Equal(160))
	})
})

type trackingWriter struct {
	buf     bytes.Buffer
	onClose func()
}

func (t *trackingWriter) Write(p []byte) (int, error) { return t.buf.Write(p) }
func (t *trackingWriter) Close() error {
	if t.onClose != nil {
		t.onClose()
	}
	return nil
}

var _ = Describe("Redactor.JSON", func() {
	It("redacts matching string literals and exact numbers while leaving everything else byte-identical", func() {
		r := redact.New([]string{`S3c"r3t\Tok`, "123456", "a<b&c>d", "a/../42"})
		raw := []byte("{\n  \"keep_html\": \"x\\u003cy\",\n  \"secret_str\": \"val=S3c\\\"r3t\\\\Tok\",\n  \"secret_html\": \"a\\u003cb\\u0026c\\u003ed\",\n  \"pin\": 123456,\n  \"other_num\": 1234567,\n  \"port\": 42,\n  \"ok\": true,\n  \"empty\": null\n}")
		got := r.JSON(raw)
		Expect(json.Valid(got)).To(BeTrue())
		Expect(string(got)).To(Equal("{\n  \"keep_html\": \"x\\u003cy\",\n  \"secret_str\": \"val=[REDACTED]\",\n  \"secret_html\": \"[REDACTED]\",\n  \"pin\": \"[REDACTED]\",\n  \"other_num\": 1234567,\n  \"port\": 42,\n  \"ok\": true,\n  \"empty\": null\n}"))
	})

	It("returns identical bytes when nothing matches", func() {
		r := redact.New([]string{"missing"})
		raw := []byte(`{"a":  1, "b": "x\u003cy"}`)
		Expect(r.JSON(raw)).To(Equal(raw))
	})
})

var _ = Describe("Context values", func() {
	It("adds values onto existing ones without mutating the parent context", func() {
		Expect(redact.ValuesFrom(context.Background())).To(BeNil())

		ctx1 := redact.WithValues(context.Background(), []string{"first", "", "first"})
		ctx2 := redact.WithValues(ctx1, []string{"second", "first"})

		Expect(redact.ValuesFrom(ctx1)).To(Equal([]string{"first"}))
		Expect(redact.ValuesFrom(ctx2)).To(Equal([]string{"first", "second"}))

		// Mutating the returned slice does not affect context state.
		got := redact.ValuesFrom(ctx2)
		got[0] = "mutated"
		Expect(redact.ValuesFrom(ctx2)).To(Equal([]string{"first", "second"}))
	})
})
