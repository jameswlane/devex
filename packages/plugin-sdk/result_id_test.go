package sdk

import (
	"bytes"
	"encoding/json"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("URL item results", func() {
	req := Request{Items: []json.RawMessage{
		json.RawMessage(`{"id":"https://vendor.test/a.rpm?token=private"}`),
		json.RawMessage(`{"id":"https://vendor.test/b.rpm?token=private"}`),
	}}
	first := Result{Item: "https://vendor.test/a.rpm", Status: StatusInstalled}
	It("does not emit another failure for a redacted success", func() {
		var out bytes.Buffer
		emit := NewEventEmitter(&out, nil)
		Expect(emit.Result(first)).To(Succeed())
		emitMissingFailures(emit, req, "failed")
		Expect(bytes.Count(out.Bytes(), []byte("\n"))).To(Equal(2))
		Expect(out.String()).To(ContainSubstring("b.rpm"))
		Expect(out.String()).NotTo(ContainSubstring("private"))
	})
	It("matches redacted results when the caller fills in missing responses", func() {
		resp := Response{Results: []Result{first}}
		synthesizeMissingFailures(&resp, req, errors.New("failed"), "")
		Expect(resp.Results).To(Equal([]Result{first, {Item: "https://vendor.test/b.rpm", Status: StatusFailed, Error: "failed"}}))
	})
})
