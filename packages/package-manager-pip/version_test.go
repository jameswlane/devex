package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("Python version clauses (#1531)", func(installed, specifier string, want bool) {
	name, operator, version := splitSpecifier(specifier)
	Expect(name).To(Equal("six"))
	Expect(satisfies(installed, operator, version)).To(Equal(want))
},
	Entry("same version", "1.16.0", "six==1.16.0", true),
	Entry("extras", "1.16.0", "six[socks,test]==1.16.0", true),
	Entry("trailing zeros", "1.16.0", "six==1.16", true),
	Entry("another version", "1.16.0", "six==1.17.0", false),
	Entry("a longer version", "1.16.1", "six==1.16", false),
	Entry("another epoch", "1!1.16.0", "six==1.16.0", false),
	Entry("pre-release spelling", "2.0rc1", "six==2.0-rc.1", true),
	Entry("a pre-release is not the release", "2.0rc1", "six==2.0", false),
	Entry("post-release spelling", "2.0.post1", "six==2.0-1", true),
	Entry("a local build of the version", "2.1.0+cu121", "six==2.1.0", true),
	Entry("a version that is not PEP 440", "2004d", "six==2004D", true),
	Entry("no version after the operator", "1.16.0", "six==", false),
	Entry("excluded", "1.16.0", "six!=1.16", false),
	Entry("not excluded", "1.17.0", "six!=1.16", true),
	Entry("newer", "1.17.0", "six>1.16", true),
	Entry("a post-release is not newer than its release", "1.16.post1", "six>1.16", false),
	Entry("a post-release of a later version", "1.17.post1", "six>1.16", true),
	Entry("a later post-release", "1.16.post2", "six>1.16.post1", true),
	Entry("older", "1.15", "six<1.16", true),
	Entry("a pre-release is not older than its release", "1.16rc1", "six<1.16", false),
	Entry("a development release is not older than its release", "1.16.dev1", "six<1.16", false),
	Entry("a pre-release of an earlier version", "1.15rc1", "six<1.16", true),
	Entry("an earlier pre-release", "1.16a1", "six<1.16rc1", true),
	Entry("compatible", "1.17.0", "six~=1.16", true),
	Entry("compatible with a zero left out", "2.0", "six~=2.0.0", true),
	Entry("older than compatible", "1.15.9", "six~=1.16", false),
	Entry("next major version", "2.0", "six~=1.16", false),
	Entry("next minor version", "1.17.0", "six~=1.16.0", false),
	Entry("development release before the version", "1.16.dev1", "six~=1.16", false),
	Entry("pre-release before the version", "1.16b2", "six~=1.16", false),
	Entry("release after a pre-release", "1.16", "six~=1.16rc1", true),
	Entry("compatible release needs two numbers", "1.16", "six~=1", false),
)
