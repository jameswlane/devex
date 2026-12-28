package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type recordedCommand struct {
	Name string
	Args []string
}

// newFakeClaudeEnv builds an Env whose fake RunCommand simulates
// `claude mcp add-json --scope user <name> <json>` and
// `claude mcp remove --scope user <name>` directly on the resolved .claude.json,
// while recording every invocation.
func newFakeClaudeEnv(home string, envVars map[string]string, installedBins ...string) (Env, *[]recordedCommand) {
	env := newTestEnv(home, envVars, installedBins...)
	var calls []recordedCommand
	env.RunCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, recordedCommand{Name: name, Args: append([]string(nil), args...)})
		claudeJSONPath := resolveClaudeMCPPath(home, env.Getenv)
		raw := map[string]any{}
		if data, err := os.ReadFile(claudeJSONPath); err == nil && len(bytes.TrimSpace(data)) > 0 {
			if unmarshalErr := json.Unmarshal(data, &raw); unmarshalErr != nil {
				return nil, unmarshalErr
			}
		}
		mcpServers, _ := raw["mcpServers"].(map[string]any)
		if mcpServers == nil {
			mcpServers = map[string]any{}
		}
		if len(args) >= 5 && args[0] == "mcp" && args[1] == "add-json" && args[2] == "--scope" && args[3] == "user" {
			srvName := args[4]
			var payload map[string]any
			if err := json.Unmarshal([]byte(args[5]), &payload); err != nil {
				return nil, fmt.Errorf("invalid add-json payload: %w", err)
			}
			mcpServers[srvName] = payload
			raw["mcpServers"] = mcpServers
		} else if len(args) >= 5 && args[0] == "mcp" && args[1] == "remove" && args[2] == "--scope" && args[3] == "user" {
			delete(mcpServers, args[4])
			raw["mcpServers"] = mcpServers
		} else {
			return nil, fmt.Errorf("unexpected fake claude args: %v", args)
		}
		if err := os.MkdirAll(filepath.Dir(claudeJSONPath), 0o700); err != nil {
			return nil, err
		}
		encoded, err := json.MarshalIndent(raw, "", "  ")
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, '\n')
		if err := os.WriteFile(claudeJSONPath, encoded, 0o600); err != nil {
			return nil, err
		}
		return []byte("ok\n"), nil
	}
	return env, &calls
}

var _ = Describe("MCP server configuration", func() {
	var (
		home string
	)

	BeforeEach(func() {
		home = GinkgoT().TempDir()
	})

	runPlugin := func(env Env, cmd string, spec Spec, extraArgs ...string) (string, error) {
		var out bytes.Buffer
		dryRun := cmd == "diff"
		for _, arg := range extraArgs {
			if arg == "--dry-run" {
				dryRun = true
			}
		}
		req := buildAgentRequest(cmd, spec, dryRun)
		_, err := sdktest.RunProvider(context.Background(), NewAgentsPluginWithDeps(env, &out), req)
		return out.String(), err
	}

	It("parses valid stdio and http mcp_servers in the plugin spec", func() {
		raw := []byte(`{
  "agents": [
    {
      "name": "codex",
      "mcp_servers": [
        {
          "name": "github",
          "transport": "http",
          "url": "https://api.githubcopilot.com/mcp/",
          "headers": {
            "Authorization": "Bearer ${env:GITHUB_TOKEN}"
          }
        },
        {
          "name": "filesystem",
          "transport": "stdio",
          "command": "npx",
          "args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"],
          "env": {
            "GITHUB_TOKEN": "${env:GITHUB_TOKEN}"
          }
        }
      ]
    }
  ]
}`)
		spec, err := ParseSpec(raw)
		Expect(err).NotTo(HaveOccurred())
		Expect(spec.Agents).To(HaveLen(1))
		Expect(spec.Agents[0].MCPServers).To(HaveLen(2))
	})

	Describe("Claude Code MCP rendering", func() {
		It("diffs only mcpServers, runs zero commands on dry-run, adds/updates/removes via CLI, preserves unmanaged servers, and is idempotent", func() {
			env, calls := newFakeClaudeEnv(home, nil, "claude")
			claudeJSON := filepath.Join(home, ".claude.json")
			Expect(os.WriteFile(claudeJSON, []byte(`{
  "userID": "keep-this-huge-unrelated-field",
  "projects": {"/work": {"allowedTools": []}},
  "mcpServers": {
    "user-custom": {
      "type": "stdio",
      "command": "my-custom-mcp",
      "args": ["--flag"]
    }
  }
}
`), 0o600)).To(Succeed())

			spec1 := Spec{
				Agents: []AgentSpec{
					{
						Name: AgentClaude,
						MCPServers: []MCPServerSpec{
							{
								Name:      "github",
								Transport: MCPTransportHTTP,
								URL:       "https://api.githubcopilot.com/mcp/",
								Headers: map[string]string{
									"Authorization": "Bearer ${env:GITHUB_TOKEN}",
									"X-Org":         "acme",
								},
							},
							{
								Name:      "filesystem",
								Transport: MCPTransportStdio,
								Command:   "npx",
								Args:      []string{"-y", "@modelcontextprotocol/server-filesystem", "/tmp"},
								Env: map[string]string{
									"GITHUB_TOKEN": "${env:GITHUB_TOKEN}",
									"LOG_LEVEL":    "info",
								},
							},
						},
					},
				},
			}

			// 1. Diff and apply --dry-run perform zero writes and zero commands,
			// and diff only shows mcpServers (not userID / projects).
			before := snapshotTree(home)
			diffOut, err := runPlugin(env, "diff", spec1)
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(BeEmpty())
			Expect(snapshotTree(home)).To(Equal(before))
			Expect(diffOut).To(ContainSubstring(claudeJSON + " (mcpServers)"))
			Expect(diffOut).To(ContainSubstring(`+  "github":`))
			Expect(diffOut).To(ContainSubstring(`"Authorization": "Bearer ${GITHUB_TOKEN}"`))
			Expect(diffOut).To(ContainSubstring(`"GITHUB_TOKEN": "${GITHUB_TOKEN}"`))
			Expect(diffOut).NotTo(ContainSubstring("keep-this-huge-unrelated-field"))

			dryOut, err := runPlugin(env, "apply", spec1, "--dry-run")
			Expect(err).NotTo(HaveOccurred())
			Expect(dryOut).To(Equal(diffOut))
			Expect(*calls).To(BeEmpty())
			Expect(snapshotTree(home)).To(Equal(before))

			// 2. Apply creates one-time backup and runs `claude mcp add-json --scope user`.
			applyOut, err := runPlugin(env, "apply", spec1)
			Expect(err).NotTo(HaveOccurred())
			Expect(applyOut).To(ContainSubstring("updated: " + claudeJSON + " (mcpServers) (backup: "))
			Expect(*calls).To(HaveLen(2))
			Expect((*calls)[0].Args[:5]).To(Equal([]string{"mcp", "add-json", "--scope", "user", "github"}))
			Expect((*calls)[0].Args[5]).To(ContainSubstring(`"type":"http"`))
			Expect((*calls)[0].Args[5]).To(ContainSubstring(`"Authorization":"Bearer ${GITHUB_TOKEN}"`))
			Expect((*calls)[1].Args[:5]).To(Equal([]string{"mcp", "add-json", "--scope", "user", "filesystem"}))
			Expect((*calls)[1].Args[5]).To(ContainSubstring(`"type":"stdio"`))
			Expect((*calls)[1].Args[5]).To(ContainSubstring(`"GITHUB_TOKEN":"${GITHUB_TOKEN}"`))

			backups, err := filepath.Glob(claudeJSON + ".devex-bak-*")
			Expect(err).NotTo(HaveOccurred())
			Expect(backups).To(HaveLen(1))

			// 3. Re-apply with identical spec runs ZERO commands and creates no second backup.
			*calls = nil
			reapplyOut, err := runPlugin(env, "apply", spec1)
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(BeEmpty())
			Expect(reapplyOut).To(ContainSubstring("unchanged: " + claudeJSON + " (mcpServers)"))
			backups2, err := filepath.Glob(claudeJSON + ".devex-bak-*")
			Expect(err).NotTo(HaveOccurred())
			Expect(backups2).To(HaveLen(1))

			// 4. Update github URL and drop filesystem -> removes filesystem, removes+re-adds github, keeps user-custom.
			*calls = nil
			spec2 := Spec{
				Agents: []AgentSpec{
					{
						Name: AgentClaude,
						MCPServers: []MCPServerSpec{
							{
								Name:      "github",
								Transport: MCPTransportHTTP,
								URL:       "https://api.githubcopilot.com/mcp/v2/",
								Headers: map[string]string{
									"Authorization": "Bearer ${env:GITHUB_TOKEN}",
								},
							},
						},
					},
				},
			}
			_, err = runPlugin(env, "apply", spec2)
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(HaveLen(3))
			Expect((*calls)[0].Args).To(Equal([]string{"mcp", "remove", "--scope", "user", "filesystem"}))
			Expect((*calls)[1].Args).To(Equal([]string{"mcp", "remove", "--scope", "user", "github"}))
			Expect((*calls)[2].Args[:5]).To(Equal([]string{"mcp", "add-json", "--scope", "user", "github"}))

			rawData, err := os.ReadFile(claudeJSON)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(rawData)).To(ContainSubstring(`"user-custom"`))
			Expect(string(rawData)).To(ContainSubstring(`"https://api.githubcopilot.com/mcp/v2/"`))
			Expect(string(rawData)).NotTo(ContainSubstring(`"filesystem"`))
		})

		It("honours CLAUDE_CONFIG_DIR for .claude.json location", func() {
			customDir := filepath.Join(home, "custom-claude")
			Expect(os.MkdirAll(customDir, 0o700)).To(Succeed())
			env, calls := newFakeClaudeEnv(home, map[string]string{"CLAUDE_CONFIG_DIR": customDir}, "claude")

			spec := Spec{
				Agents: []AgentSpec{{
					Name: AgentClaude,
					MCPServers: []MCPServerSpec{{
						Name:      "devex",
						Transport: MCPTransportStdio,
						Command:   "devex",
						Args:      []string{"mcp", "serve"},
					}},
				}},
			}
			out, err := runPlugin(env, "apply", spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(HaveLen(1))
			Expect(out).To(ContainSubstring(filepath.Join(customDir, ".claude.json") + " (mcpServers)"))
			Expect(filepath.Join(customDir, ".claude.json")).To(BeAnExistingFile())
		})

		It("skips Claude MCP with a hint when the claude binary is not on PATH", func() {
			Expect(os.MkdirAll(filepath.Join(home, ".claude"), 0o700)).To(Succeed())
			env, calls := newFakeClaudeEnv(home, nil) // claude dir exists, binary NOT on PATH

			spec := Spec{
				Agents: []AgentSpec{{
					Name:         AgentClaude,
					Instructions: "Hello",
					MCPServers: []MCPServerSpec{{
						Name:      "devex",
						Transport: MCPTransportStdio,
						Command:   "devex",
						Args:      []string{"mcp", "serve"},
					}},
				}},
			}
			out, err := runPlugin(env, "apply", spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(BeEmpty())
			Expect(out).To(ContainSubstring("claude binary not found on PATH"))
			Expect(filepath.Join(home, ".claude.json")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, ".claude", "CLAUDE.md")).To(BeAnExistingFile())
		})

		It("errors on unmanaged conflict and adopts identical unmanaged Claude MCP server", func() {
			env, calls := newFakeClaudeEnv(home, nil, "claude")
			claudeJSON := filepath.Join(home, ".claude.json")
			Expect(os.WriteFile(claudeJSON, []byte(`{
  "mcpServers": {
    "github": {
      "type": "http",
      "url": "https://other.example.com/mcp"
    },
    "devex": {
      "command": "devex",
      "args": ["mcp", "serve"]
    }
  }
}
`), 0o600)).To(Succeed())

			// Conflict on github: zero commands, error returned.
			conflictSpec := Spec{
				Agents: []AgentSpec{{
					Name: AgentClaude,
					MCPServers: []MCPServerSpec{{
						Name:      "github",
						Transport: MCPTransportHTTP,
						URL:       "https://api.githubcopilot.com/mcp/",
					}},
				}},
			}
			_, err := runPlugin(env, "apply", conflictSpec)
			Expect(err).To(MatchError(ContainSubstring("not managed by DevEx")))
			Expect(*calls).To(BeEmpty())

			// Identical devex entry (even without explicit type:"stdio"): adopted with zero commands.
			adoptSpec := Spec{
				Agents: []AgentSpec{{
					Name: AgentClaude,
					MCPServers: []MCPServerSpec{{
						Name:      "devex",
						Transport: MCPTransportStdio,
						Command:   "devex",
						Args:      []string{"mcp", "serve"},
					}},
				}},
			}
			out, err := runPlugin(env, "apply", adoptSpec)
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(BeEmpty())
			Expect(out).To(ContainSubstring("unchanged:"))

			// Dropping adopted devex removes it now that DevEx owns it.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(HaveLen(1))
			Expect((*calls)[0].Args).To(Equal([]string{"mcp", "remove", "--scope", "user", "devex"}))
		})
	})

	Describe("Codex MCP rendering and TOML preservation", func() {
		It("adds, updates (including subtables), removes, preserves comments/unmanaged tables byte-for-byte, and is idempotent", func() {
			env := newTestEnv(home, nil, "codex")
			configPath := filepath.Join(home, ".codex", "config.toml")
			Expect(os.MkdirAll(filepath.Dir(configPath), 0o700)).To(Succeed())
			initial := strings.Join([]string{
				"# Top file comment",
				`model = "gpt-5"`,
				"",
				"# Unmanaged server comment",
				"[mcp_servers.user_local]",
				`command = "my-local-mcp"`,
				`args = ["--verbose"]`,
				"",
				"# Another section comment",
				"[profiles.fast]",
				`model = "gpt-5-mini"`,
				"",
			}, "\n")
			Expect(os.WriteFile(configPath, []byte(initial), 0o600)).To(Succeed())

			spec1 := Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{
						{
							Name:      "github",
							Transport: MCPTransportHTTP,
							URL:       "https://api.githubcopilot.com/mcp/",
							Headers: map[string]string{
								"Authorization": "Bearer ${env:GITHUB_TOKEN}",
								"X-Tenant-Key":  "${env:TENANT_KEY}",
								"X-Region":      "us-east-1",
							},
						},
						{
							Name:      "filesystem",
							Transport: MCPTransportStdio,
							Command:   "npx",
							Args:      []string{"-y", "@modelcontextprotocol/server-filesystem", "/tmp"},
							Env: map[string]string{
								"GITHUB_TOKEN": "${env:GITHUB_TOKEN}",
								"LOG_LEVEL":    "debug",
							},
						},
					},
				}},
			}

			// Dry-run does not touch disk.
			before := snapshotTree(home)
			diffOut, err := runPlugin(env, "diff", spec1)
			Expect(err).NotTo(HaveOccurred())
			Expect(diffOut).To(ContainSubstring("[mcp_servers.github]"))
			Expect(diffOut).To(ContainSubstring(`bearer_token_env_var = "GITHUB_TOKEN"`))
			Expect(diffOut).To(ContainSubstring(`env_http_headers = { X-Tenant-Key = "TENANT_KEY" }`))
			Expect(diffOut).To(ContainSubstring(`http_headers = { X-Region = "us-east-1" }`))
			Expect(diffOut).To(ContainSubstring(`env_vars = ["GITHUB_TOKEN"]`))
			Expect(diffOut).To(ContainSubstring(`env = { LOG_LEVEL = "debug" }`))
			Expect(snapshotTree(home)).To(Equal(before))

			// Apply writes config.toml and preserves existing comments & tables byte-for-byte.
			_, err = runPlugin(env, "apply", spec1)
			Expect(err).NotTo(HaveOccurred())
			got1, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(got1)).To(HavePrefix(initial))

			var parsed map[string]any
			_, err = toml.Decode(string(got1), &parsed)
			Expect(err).NotTo(HaveOccurred())

			// Idempotent re-apply leaves mtime untouched.
			past := time.Now().Add(-10 * time.Second).Truncate(time.Second)
			Expect(os.Chtimes(configPath, past, past)).To(Succeed())
			stBefore, err := os.Stat(configPath)
			Expect(err).NotTo(HaveOccurred())
			outReapply, err := runPlugin(env, "apply", spec1)
			Expect(err).NotTo(HaveOccurred())
			Expect(outReapply).To(ContainSubstring("unchanged: " + configPath))
			stAfter, err := os.Stat(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(stAfter.ModTime()).To(Equal(stBefore.ModTime()))

			// Manually introduce a [mcp_servers.filesystem.env] subtable and a trailing section comment
			// to verify replacement/removal cleans subtables and preserves comments for following sections.
			withSubtable := strings.Join([]string{
				"# Top file comment",
				`model = "gpt-5"`,
				"",
				"[mcp_servers.filesystem]",
				`command = "npx"`,
				`args = ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]`,
				"",
				"[mcp_servers.filesystem.env]",
				`LOG_LEVEL = "debug"`,
				"",
				"# Comment belonging to user_local",
				"[mcp_servers.user_local]",
				`command = "my-local-mcp"`,
				"",
				"[mcp_servers.github]",
				`url = "https://api.githubcopilot.com/mcp/"`,
				`bearer_token_env_var = "GITHUB_TOKEN"`,
				"",
			}, "\n")
			Expect(os.WriteFile(configPath, []byte(withSubtable), 0o600)).To(Succeed())

			// Update github and remove filesystem.
			spec2 := Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "github",
						Transport: MCPTransportHTTP,
						URL:       "https://api.githubcopilot.com/mcp/v2/",
						Headers: map[string]string{
							"Authorization": "Bearer ${env:GITHUB_TOKEN}",
						},
					}},
				}},
			}
			_, err = runPlugin(env, "apply", spec2)
			Expect(err).NotTo(HaveOccurred())
			got2, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			text2 := string(got2)
			Expect(text2).NotTo(ContainSubstring("[mcp_servers.filesystem"))
			Expect(text2).To(ContainSubstring("# Comment belonging to user_local\n[mcp_servers.user_local]\ncommand = \"my-local-mcp\""))
			Expect(text2).To(ContainSubstring(`url = "https://api.githubcopilot.com/mcp/v2/"`))

			// Removing the last managed server restores cleanly while keeping unmanaged user_local.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			got3, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(got3)).NotTo(ContainSubstring("[mcp_servers.github]"))
			Expect(string(got3)).To(ContainSubstring("[mcp_servers.user_local]"))
		})

		It("returns a clear error when a Codex env reference key differs from the referenced variable name", func() {
			env := newTestEnv(home, nil, "codex")
			spec := Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "github",
						Transport: MCPTransportStdio,
						Command:   "github-mcp",
						Env: map[string]string{
							"GH_TOKEN": "${env:GITHUB_TOKEN}",
						},
					}},
				}},
			}
			_, err := runPlugin(env, "apply", spec)
			Expect(err).To(MatchError(And(
				ContainSubstring("codex"),
				ContainSubstring("github"),
				ContainSubstring("GH_TOKEN"),
				ContainSubstring("GITHUB_TOKEN"),
			)))
		})

		It("rejects unmanaged Codex server conflict and adopts identical unmanaged server", func() {
			env := newTestEnv(home, nil, "codex")
			configPath := filepath.Join(home, ".codex", "config.toml")
			Expect(os.MkdirAll(filepath.Dir(configPath), 0o700)).To(Succeed())
			Expect(os.WriteFile(configPath, []byte("[mcp_servers.devex]\ncommand = \"devex\"\nargs = [\"mcp\", \"serve\"]\n\n[mcp_servers.github]\nurl = \"https://other.example.com\"\n"), 0o600)).To(Succeed())

			_, err := runPlugin(env, "apply", Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "github",
						Transport: MCPTransportHTTP,
						URL:       "https://api.githubcopilot.com/mcp/",
					}},
				}},
			})
			Expect(err).To(MatchError(ContainSubstring("not managed by DevEx")))

			// Adopting identical devex entry is unchanged and tracks ownership.
			out, err := runPlugin(env, "apply", Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "devex",
						Transport: MCPTransportStdio,
						Command:   "devex",
						Args:      []string{"mcp", "serve"},
					}},
				}},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring("unchanged: " + configPath))

			// Removing adopted devex removes only devex, keeping github.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			after, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(after)).NotTo(ContainSubstring("[mcp_servers.devex]"))
			Expect(string(after)).To(ContainSubstring("[mcp_servers.github]"))
		})
	})

	Describe("Gemini CLI and OpenCode MCP rendering", func() {
		DescribeTable("adds, updates, removes, preserves unmanaged servers, rejects conflicts, adopts identical, and is idempotent",
			func(agentName, binaryName, settingsRel, rootKey, initialJSON, expectedHTTPField, expectedEnvField, expectedRef string) {
				env := newTestEnv(home, nil, binaryName)
				settingsPath := filepath.Join(home, filepath.FromSlash(settingsRel))
				Expect(os.MkdirAll(filepath.Dir(settingsPath), 0o700)).To(Succeed())
				Expect(os.WriteFile(settingsPath, []byte(initialJSON), 0o600)).To(Succeed())

				spec1 := Spec{
					Agents: []AgentSpec{{
						Name: agentName,
						MCPServers: []MCPServerSpec{
							{
								Name:      "github",
								Transport: MCPTransportHTTP,
								URL:       "https://api.githubcopilot.com/mcp/",
								Headers: map[string]string{
									"Authorization": "Bearer ${env:GITHUB_TOKEN}",
								},
							},
							{
								Name:      "filesystem",
								Transport: MCPTransportStdio,
								Command:   "npx",
								Args:      []string{"-y", "@modelcontextprotocol/server-filesystem", "/tmp"},
								Env: map[string]string{
									"GITHUB_TOKEN": "${env:GITHUB_TOKEN}",
								},
							},
						},
					}},
				}

				// Dry-run makes zero writes.
				before := snapshotTree(home)
				diffOut, err := runPlugin(env, "diff", spec1)
				Expect(err).NotTo(HaveOccurred())
				Expect(diffOut).To(ContainSubstring(expectedHTTPField))
				Expect(diffOut).To(ContainSubstring(expectedEnvField))
				Expect(diffOut).To(ContainSubstring(expectedRef))
				Expect(snapshotTree(home)).To(Equal(before))

				// Apply adds both servers and preserves unmanaged server + backup.
				applyOut, err := runPlugin(env, "apply", spec1)
				Expect(err).NotTo(HaveOccurred())
				Expect(applyOut).To(ContainSubstring("updated: " + settingsPath + " (backup: "))

				data1, err := os.ReadFile(settingsPath)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data1)).To(ContainSubstring(`"user-existing"`))
				Expect(string(data1)).To(ContainSubstring(`"github"`))
				Expect(string(data1)).To(ContainSubstring(`"filesystem"`))
				Expect(string(data1)).To(ContainSubstring(expectedHTTPField))
				Expect(string(data1)).To(ContainSubstring("Bearer " + expectedRef))
				if agentName == AgentOpenCode {
					Expect(string(data1)).To(ContainSubstring(`"type": "local"`))
					Expect(string(data1)).To(ContainSubstring(`"type": "remote"`))
					Expect(string(data1)).To(ContainSubstring(`"enabled": true`))
					Expect(string(data1)).To(ContainSubstring(`"npx"`))
				}

				// Idempotent re-apply leaves mtime untouched.
				past := time.Now().Add(-10 * time.Second).Truncate(time.Second)
				Expect(os.Chtimes(settingsPath, past, past)).To(Succeed())
				stBefore, err := os.Stat(settingsPath)
				Expect(err).NotTo(HaveOccurred())
				reapplyOut, err := runPlugin(env, "apply", spec1)
				Expect(err).NotTo(HaveOccurred())
				Expect(reapplyOut).To(ContainSubstring("unchanged: " + settingsPath))
				stAfter, err := os.Stat(settingsPath)
				Expect(err).NotTo(HaveOccurred())
				Expect(stAfter.ModTime()).To(Equal(stBefore.ModTime()))

				// Update github and remove filesystem.
				spec2 := Spec{
					Agents: []AgentSpec{{
						Name: agentName,
						MCPServers: []MCPServerSpec{{
							Name:      "github",
							Transport: MCPTransportHTTP,
							URL:       "https://api.githubcopilot.com/mcp/v2/",
							Headers: map[string]string{
								"Authorization": "Bearer ${env:GITHUB_TOKEN}",
							},
						}},
					}},
				}
				_, err = runPlugin(env, "apply", spec2)
				Expect(err).NotTo(HaveOccurred())
				data2, err := os.ReadFile(settingsPath)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data2)).To(ContainSubstring(`"user-existing"`))
				Expect(string(data2)).To(ContainSubstring(`"https://api.githubcopilot.com/mcp/v2/"`))
				Expect(string(data2)).NotTo(ContainSubstring(`"filesystem"`))

				// Conflict on unmanaged user-existing server with different config fails without writing.
				beforeConflict := snapshotTree(home)
				_, err = runPlugin(env, "apply", Spec{
					Agents: []AgentSpec{{
						Name: agentName,
						MCPServers: []MCPServerSpec{{
							Name:      "user-existing",
							Transport: MCPTransportStdio,
							Command:   "different-cmd",
						}},
					}},
				})
				Expect(err).To(MatchError(ContainSubstring("not managed by DevEx")))
				Expect(snapshotTree(home)).To(Equal(beforeConflict))

				// Remove github; unmanaged user-existing remains under rootKey.
				_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: agentName}}})
				Expect(err).NotTo(HaveOccurred())
				data3, err := os.ReadFile(settingsPath)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data3)).To(ContainSubstring(`"` + rootKey + `"`))
				Expect(string(data3)).To(ContainSubstring(`"user-existing"`))
				Expect(string(data3)).NotTo(ContainSubstring(`"github"`))
			},
			Entry("gemini",
				AgentGemini, "gemini", ".gemini/settings.json", "mcpServers",
				"{\n  \"mcpServers\": {\n    \"user-existing\": {\n      \"command\": \"keep-me\"\n    }\n  }\n}\n",
				`"httpUrl": "https://api.githubcopilot.com/mcp/"`,
				`"env": {`,
				`${GITHUB_TOKEN}`,
			),
			Entry("opencode",
				AgentOpenCode, "opencode", ".config/opencode/opencode.json", "mcp",
				"{\n  \"mcp\": {\n    \"user-existing\": {\n      \"type\": \"local\",\n      \"command\": [\"keep-me\"],\n      \"enabled\": true\n    }\n  }\n}\n",
				`"url": "https://api.githubcopilot.com/mcp/"`,
				`"environment": {`,
				`{env:GITHUB_TOKEN}`,
			),
		)
	})

	Describe("Secret policy and existing literal-secret warnings", func() {
		DescribeTable("rejects literal secrets in spec without echoing the secret value",
			func(srv MCPServerSpec, secretVal, expectedFieldSubstr string) {
				_, err := ParseSpec(mustMarshalSpec(Spec{
					Agents: []AgentSpec{{
						Name:       AgentCodex,
						MCPServers: []MCPServerSpec{srv},
					}},
				}))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(srv.Name))
				Expect(err.Error()).To(ContainSubstring(expectedFieldSubstr))
				Expect(err.Error()).NotTo(ContainSubstring(secretVal))
			},
			Entry("secret env key with plain literal",
				MCPServerSpec{Name: "gh", Transport: MCPTransportStdio, Command: "mcp", Env: map[string]string{"GITHUB_TOKEN": "super-secret-value"}},
				"super-secret-value", "env.GITHUB_TOKEN",
			),
			Entry("PAT env key with plain literal",
				MCPServerSpec{Name: "az", Transport: MCPTransportStdio, Command: "mcp", Env: map[string]string{"AZURE_PAT": "my-pat-value"}},
				"my-pat-value", "env.AZURE_PAT",
			),
			Entry("Authorization header with literal Bearer token",
				MCPServerSpec{Name: "api", Transport: MCPTransportHTTP, URL: "https://api.example.com/mcp", Headers: map[string]string{"Authorization": "Bearer literal-bearer-token"}},
				"literal-bearer-token", "headers.Authorization",
			),
			Entry("non-secret env key containing ghp_ token",
				MCPServerSpec{Name: "gh", Transport: MCPTransportStdio, Command: "mcp", Env: map[string]string{"EXTRA": "ghp_1234567890abcdef"}},
				"ghp_1234567890abcdef", "env.EXTRA",
			),
			Entry("non-secret header containing sk-ant- key",
				MCPServerSpec{Name: "ai", Transport: MCPTransportHTTP, URL: "https://api.example.com/mcp", Headers: map[string]string{"X-Custom": "sk-ant-secret123456"}},
				"sk-ant-secret123456", "headers.X-Custom",
			),
			Entry("stdio arg containing AKIA AWS key",
				MCPServerSpec{Name: "aws", Transport: MCPTransportStdio, Command: "mcp", Args: []string{"--key=AKIAIOSFODNN7EXAMPLE"}},
				"AKIAIOSFODNN7EXAMPLE", "args[0]",
			),
			Entry("HTTP URL query parameter with token",
				MCPServerSpec{Name: "q", Transport: MCPTransportHTTP, URL: "https://api.example.com/mcp?api_key=raw-query-secret"},
				"raw-query-secret", "url",
			),
			Entry("HTTP URL with embedded userinfo credentials",
				MCPServerSpec{Name: "u", Transport: MCPTransportHTTP, URL: "https://user:raw-pass-secret@api.example.com/mcp"},
				"raw-pass-secret", "url",
			),
			Entry("keyring reference unsupported in v1",
				MCPServerSpec{Name: "kr", Transport: MCPTransportStdio, Command: "mcp", Env: map[string]string{"GITHUB_TOKEN": "${keyring:github}"}},
				"${keyring:github}", "keyring",
			),
		)

		It("allows non-secret literal env vars such as PATH and LOG_LEVEL", func() {
			_, err := ParseSpec(mustMarshalSpec(Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "fs",
						Transport: MCPTransportStdio,
						Command:   "npx",
						Env: map[string]string{
							"PATH":      "/usr/local/bin:/usr/bin",
							"LOG_LEVEL": "info",
						},
					}},
				}},
			}))
			Expect(err).NotTo(HaveOccurred())
		})

		It("warns without echoing values when existing native MCP configs contain literal secrets (and ignores safe native refs)", func() {
			env, _ := newFakeClaudeEnv(home, nil, "claude", "codex", "gemini", "opencode")

			claudeSecret := "ghp_claudeSecretToken12345"
			codexSecret := "sk-ant-codexSecret12345"
			geminiSecret := "AIzaSyGeminiLiteralSecret12345"
			opencodeSecret := "glpat-opencodeSecret12345"

			Expect(os.WriteFile(filepath.Join(home, ".claude.json"), []byte(fmt.Sprintf(`{
  "mcpServers": {
    "safe": {"type": "http", "url": "https://safe.example.com", "headers": {"Authorization": "Bearer ${SAFE_TOKEN}"}},
    "leaky-claude": {"type": "http", "url": "https://leaky.example.com", "headers": {"Authorization": "Bearer %s"}}
  }
}
`, claudeSecret)), 0o600)).To(Succeed())

			Expect(os.MkdirAll(filepath.Join(home, ".codex"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(fmt.Sprintf(`
[mcp_servers.safe_codex]
url = "https://safe.example.com"
bearer_token_env_var = "SAFE_TOKEN"
env_http_headers = { "X-API-Key" = "SAFE_KEY" }

[mcp_servers.leaky_codex]
command = "mcp"
env = { OPENAI_API_KEY = "%s" }
`, codexSecret)), 0o600)).To(Succeed())

			Expect(os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), []byte(fmt.Sprintf(`{
  "mcpServers": {
    "safe": {"httpUrl": "https://safe.example.com", "headers": {"Authorization": "Bearer $SAFE_TOKEN"}},
    "leaky-gemini": {"command": "mcp", "env": {"GOOGLE_KEY": "%s"}}
  }
}
`, geminiSecret)), 0o600)).To(Succeed())

			Expect(os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, ".config", "opencode", "opencode.json"), []byte(fmt.Sprintf(`{
  "mcp": {
    "safe": {"type": "remote", "url": "https://safe.example.com", "headers": {"Authorization": "Bearer {env:SAFE_TOKEN}"}, "enabled": true},
    "leaky-opencode": {"type": "local", "command": ["mcp"], "environment": {"GITLAB_TOKEN": "%s"}, "enabled": true}
  }
}
`, opencodeSecret)), 0o600)).To(Succeed())

			spec := Spec{
				Agents: []AgentSpec{
					{Name: AgentClaude},
					{Name: AgentCodex},
					{Name: AgentGemini},
					{Name: AgentOpenCode},
				},
			}

			for _, subcmd := range []string{"diff", "apply"} {
				out, err := runPlugin(env, subcmd, spec)
				Expect(err).NotTo(HaveOccurred())
				Expect(out).To(ContainSubstring(`warning: claude MCP server "leaky-claude" field headers.Authorization`))
				Expect(out).To(ContainSubstring(`warning: codex MCP server "leaky_codex" field env.OPENAI_API_KEY`))
				Expect(out).To(ContainSubstring(`warning: gemini MCP server "leaky-gemini" field env.GOOGLE_KEY`))
				Expect(out).To(ContainSubstring(`warning: opencode MCP server "leaky-opencode" field environment.GITLAB_TOKEN`))
				Expect(out).NotTo(ContainSubstring(`"safe"`))
				Expect(out).NotTo(ContainSubstring(`"safe_codex"`))
				Expect(out).NotTo(ContainSubstring(claudeSecret))
				Expect(out).NotTo(ContainSubstring(codexSecret))
				Expect(out).NotTo(ContainSubstring(geminiSecret))
				Expect(out).NotTo(ContainSubstring(opencodeSecret))
			}
		})

		It("enforces secret policy for Cookie, Proxy-Authorization, secret CLI flags in args, and allows AUTH_MODE", func() {
			for _, tc := range []struct {
				srv    MCPServerSpec
				secret string
			}{
				{
					srv:    MCPServerSpec{Name: "c1", Transport: MCPTransportHTTP, URL: "https://api.example.com/mcp", Headers: map[string]string{"Cookie": "session=raw-cookie-123"}},
					secret: "raw-cookie-123",
				},
				{
					srv:    MCPServerSpec{Name: "c2", Transport: MCPTransportHTTP, URL: "https://api.example.com/mcp", Headers: map[string]string{"Proxy-Authorization": "Basic dXNlcjpwYXNz"}},
					secret: "dXNlcjpwYXNz",
				},
				{
					srv:    MCPServerSpec{Name: "c3", Transport: MCPTransportStdio, Command: "mcp", Args: []string{"--token", "plain-arg-secret"}},
					secret: "plain-arg-secret",
				},
				{
					srv:    MCPServerSpec{Name: "c4", Transport: MCPTransportStdio, Command: "mcp", Args: []string{"--API-KEY=plain-eq-secret"}},
					secret: "plain-eq-secret",
				},
				{
					srv:    MCPServerSpec{Name: "c5", Transport: MCPTransportStdio, Command: "mcp", Args: []string{"--auth-token", "${env:MY_TOKEN}"}},
					secret: "${env:MY_TOKEN}",
				},
			} {
				_, err := ParseSpec(mustMarshalSpec(Spec{
					Agents: []AgentSpec{{Name: AgentCodex, MCPServers: []MCPServerSpec{tc.srv}}},
				}))
				Expect(err).To(HaveOccurred(), "expected %s to fail validation", tc.srv.Name)
				Expect(err.Error()).NotTo(ContainSubstring(tc.secret))
			}

			// AUTH_MODE=oauth must be allowed (AUTH alone is too broad).
			_, err := ParseSpec(mustMarshalSpec(Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "ok-auth-mode",
						Transport: MCPTransportStdio,
						Command:   "mcp",
						Env:       map[string]string{"AUTH_MODE": "oauth"},
					}},
				}},
			}))
			Expect(err).NotTo(HaveOccurred())

			// Existing-config scanners warn on Cookie, Proxy-Authorization, and secret args flags,
			// and do not warn on AUTH_MODE=oauth.
			env, _ := newFakeClaudeEnv(home, nil, "claude", "codex")
			Expect(os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{
  "mcpServers": {
    "ok": {"type": "stdio", "command": "mcp", "env": {"AUTH_MODE": "oauth"}},
    "bad-hdr": {"type": "http", "url": "https://api.example.com", "headers": {"Cookie": "sid=xyz", "Proxy-Authorization": "Basic abc"}},
    "bad-arg": {"type": "stdio", "command": "mcp", "args": ["--password", "lit-pass"]}
  }
}
`), 0o600)).To(Succeed())
			Expect(os.MkdirAll(filepath.Join(home, ".codex"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(`
[mcp_servers.ok_codex]
command = "mcp"
env = { AUTH_MODE = "oauth" }

[mcp_servers.bad_codex]
command = "mcp"
args = ["--access-token=lit-tok"]
http_headers = { Cookie = "sid=codex", "Proxy-Authorization" = "Basic codex" }
`), 0o600)).To(Succeed())

			out, err := runPlugin(env, "diff", Spec{Agents: []AgentSpec{{Name: AgentClaude}, {Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring(`warning: claude MCP server "bad-hdr" field headers.Cookie`))
			Expect(out).To(ContainSubstring(`warning: claude MCP server "bad-hdr" field headers.Proxy-Authorization`))
			Expect(out).To(ContainSubstring(`warning: claude MCP server "bad-arg" field args[1]`))
			Expect(out).To(ContainSubstring(`warning: codex MCP server "bad_codex" field args[0]`))
			Expect(out).To(ContainSubstring(`warning: codex MCP server "bad_codex" field http_headers.Cookie`))
			Expect(out).To(ContainSubstring(`warning: codex MCP server "bad_codex" field http_headers.Proxy-Authorization`))
			Expect(out).NotTo(ContainSubstring(`"ok"`))
			Expect(out).NotTo(ContainSubstring(`"ok_codex"`))
		})

		It("rejects MCP server names starting with a hyphen and allows a leading underscore", func() {
			for _, badName := range []string{"-flag", "--scope"} {
				_, err := ParseSpec(mustMarshalSpec(Spec{
					Agents: []AgentSpec{{
						Name: AgentClaude,
						MCPServers: []MCPServerSpec{{
							Name:      badName,
							Transport: MCPTransportStdio,
							Command:   "mcp",
						}},
					}},
				}))
				Expect(err).To(HaveOccurred(), "expected name %q to be rejected", badName)
			}
			_, err := ParseSpec(mustMarshalSpec(Spec{
				Agents: []AgentSpec{{
					Name: AgentClaude,
					MCPServers: []MCPServerSpec{{
						Name:      "_leading",
						Transport: MCPTransportStdio,
						Command:   "mcp",
					}},
				}},
			}))
			Expect(err).NotTo(HaveOccurred())
		})

		It("rejects literal values for AUTH secret keys while allowing AUTH_MODE/TYPE/METHOD/PROVIDER/URL/ENABLED/DISABLED", func() {
			for _, key := range []string{"AUTH", "X_AUTH", "AUTH_KEY", "BASIC_AUTH"} {
				_, err := ParseSpec(mustMarshalSpec(Spec{
					Agents: []AgentSpec{{
						Name: AgentCodex,
						MCPServers: []MCPServerSpec{{
							Name:      "bad-auth",
							Transport: MCPTransportStdio,
							Command:   "mcp",
							Env:       map[string]string{key: "raw-auth-literal"},
						}},
					}},
				}))
				Expect(err).To(HaveOccurred(), "expected key %q to be rejected", key)
				Expect(err.Error()).NotTo(ContainSubstring("raw-auth-literal"))
			}

			_, err := ParseSpec(mustMarshalSpec(Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "ok-auth-meta",
						Transport: MCPTransportStdio,
						Command:   "mcp",
						Env: map[string]string{
							"AUTH_MODE":     "oauth",
							"AUTH_TYPE":     "pkce",
							"AUTH_METHOD":   "device",
							"AUTH_PROVIDER": "github",
							"AUTH_URL":      "https://auth.example.com",
							"AUTH_ENABLED":  "true",
							"AUTH_DISABLED": "false",
						},
					}},
				}},
			}))
			Expect(err).NotTo(HaveOccurred())
		})

		It("redacts literal secrets in diff output (including removed entries and context lines) without mutating written files", func() {
			env, _ := newFakeClaudeEnv(home, nil, "claude", "codex")
			codexConfig := filepath.Join(home, ".codex", "config.toml")
			Expect(os.MkdirAll(filepath.Dir(codexConfig), 0o700)).To(Succeed())

			codexRemovedSecret := "codex-literal-bearer-999"
			codexContextSecret := "sk-ant-codexContextSecret888"
			claudeContextSecret := "ghp_claudeContextSecret7777"
			claudeCookieSecret := "session=claude-cookie-secret-666"

			// Seed managed state so Codex will remove "old_srv" which has a literal secret.
			statePath := filepath.Join(env.StateDir(home), "agents", "managed.json")
			Expect(SaveManagedState(statePath, ManagedState{
				Version: 1,
				Agents: map[string]AgentManagedState{
					AgentCodex: {MCPOwned: map[string][]string{codexConfig: {"old_srv"}}},
				},
			})).To(Succeed())
			Expect(os.WriteFile(codexConfig, []byte(fmt.Sprintf(`
[mcp_servers.user_keep]
command = "mcp"
env = { OPENAI_API_KEY = "%s" }

[mcp_servers.old_srv]
url = "https://old.example.com/mcp"
http_headers = { Authorization = "Bearer %s" }
`, codexContextSecret, codexRemovedSecret)), 0o600)).To(Succeed())

			claudeJSON := filepath.Join(home, ".claude.json")
			Expect(os.WriteFile(claudeJSON, []byte(fmt.Sprintf(`{
  "mcpServers": {
    "user-keep": {
      "type": "http",
      "url": "https://keep.example.com",
      "headers": {
        "Cookie": "%s",
        "X-Note": "%s"
      }
    }
  }
}
`, claudeCookieSecret, claudeContextSecret)), 0o600)).To(Succeed())

			spec := Spec{
				Agents: []AgentSpec{
					{
						Name: AgentClaude,
						MCPServers: []MCPServerSpec{{
							Name:      "devex",
							Transport: MCPTransportStdio,
							Command:   "devex",
							Args:      []string{"mcp", "serve"},
						}},
					},
					{Name: AgentCodex},
				},
			}

			diffOut, err := runPlugin(env, "diff", spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(diffOut).To(ContainSubstring("***"))
			Expect(diffOut).NotTo(ContainSubstring(codexRemovedSecret))
			Expect(diffOut).NotTo(ContainSubstring(codexContextSecret))
			Expect(diffOut).NotTo(ContainSubstring(claudeContextSecret))
			Expect(diffOut).NotTo(ContainSubstring(claudeCookieSecret))

			// Apply must still write the untouched unmanaged server's value verbatim (never "***").
			_, err = runPlugin(env, "apply", spec)
			Expect(err).NotTo(HaveOccurred())
			writtenCodex, err := os.ReadFile(codexConfig)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(writtenCodex)).To(ContainSubstring(codexContextSecret))
			Expect(string(writtenCodex)).NotTo(ContainSubstring("***"))
		})
	})

	Describe("Review hardening regressions", func() {
		It("preserves following unmanaged TOML table when removing a managed server whose multiline literal string contains triple double-quotes", func() {
			existing := strings.Join([]string{
				"[mcp_servers.managed]",
				`command = "node"`,
				"args = ['''",
				`fake = """`,
				"''']",
				"",
				"[profiles.fast]",
				`model = "gpt-5"`,
				"",
			}, "\n")

			after, changed, owned, err := EditTOMLMCPServers(existing, map[string]CodexMCPTable{}, nil, []string{"managed"})
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).To(BeTrue())
			Expect(owned).To(BeEmpty())
			Expect(after).NotTo(ContainSubstring("[mcp_servers.managed]"))
			Expect(after).To(ContainSubstring("[profiles.fast]"))
			Expect(after).To(ContainSubstring(`model = "gpt-5"`))
		})

		It("rejects inline mcp_servers table and dotted/inline managed server definitions before adopting or writing", func() {
			// 1. Top-level inline table mcp_servers = { ... } when adding a new server.
			inlineRoot := "mcp_servers = { other = { command = \"y\" } }\n"
			_, _, _, err := EditTOMLMCPServers(inlineRoot, map[string]CodexMCPTable{
				"github": {URL: "https://api.githubcopilot.com/mcp/"},
			}, []string{"github"}, nil)
			Expect(err).To(MatchError(ContainSubstring("as standard tables so DevEx can manage them")))

			// 2. Top-level dotted keys defining a server identical to desired (must NOT adopt).
			dottedRoot := "mcp_servers.foo.command = \"x\"\n"
			_, _, _, err = EditTOMLMCPServers(dottedRoot, map[string]CodexMCPTable{
				"foo": {Command: "x"},
			}, []string{"foo"}, nil)
			Expect(err).To(MatchError(ContainSubstring("as standard tables so DevEx can manage them")))

			// 3. [mcp_servers] with inline table entry identical to desired (must NOT adopt).
			inlineUnderHeader := "[mcp_servers]\nfoo = { command = \"x\" }\n"
			_, _, _, err = EditTOMLMCPServers(inlineUnderHeader, map[string]CodexMCPTable{
				"foo": {Command: "x"},
			}, []string{"foo"}, nil)
			Expect(err).To(MatchError(ContainSubstring("as standard tables so DevEx can manage them")))
		})

		It("scopes MCP ownership by resolved config path so switching CODEX_HOME does not delete unrelated servers", func() {
			dirA := filepath.Join(home, "codex-a")
			dirB := filepath.Join(home, "codex-b")
			Expect(os.MkdirAll(dirA, 0o700)).To(Succeed())
			Expect(os.MkdirAll(dirB, 0o700)).To(Succeed())

			envA := newTestEnv(home, map[string]string{"CODEX_HOME": dirA}, "codex")
			envB := newTestEnv(home, map[string]string{"CODEX_HOME": dirB}, "codex")

			// Apply "shared" under CODEX_HOME=dirA.
			specWithShared := Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "shared",
						Transport: MCPTransportStdio,
						Command:   "cmd-a",
					}},
				}},
			}
			_, err := runPlugin(envA, "apply", specWithShared)
			Expect(err).NotTo(HaveOccurred())

			// Place an unrelated server also named "shared" in dirB/config.toml.
			dirBConfig := filepath.Join(dirB, "config.toml")
			Expect(os.WriteFile(dirBConfig, []byte("[mcp_servers.shared]\ncommand = \"unrelated-b\"\n"), 0o600)).To(Succeed())

			// Switching to CODEX_HOME=dirB with a conflicting spec must report an unmanaged conflict.
			_, err = runPlugin(envB, "apply", specWithShared)
			Expect(err).To(MatchError(ContainSubstring("not managed by DevEx")))

			// Switching to CODEX_HOME=dirB with empty MCP servers must NOT delete dirB's unrelated "shared".
			_, err = runPlugin(envB, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			dataB, err := os.ReadFile(dirBConfig)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(dataB)).To(ContainSubstring("[mcp_servers.shared]"))
			Expect(string(dataB)).To(ContainSubstring(`command = "unrelated-b"`))

		})

		It("persists partial ownership checkpoints when a later write or Claude MCP command fails within the same agent", func() {
			// Part A: Codex writes config.toml (MCP server) then fails writing rules/devex.rules.
			envCodex := newTestEnv(home, nil, "codex")
			codexDir := filepath.Join(home, ".codex")
			Expect(os.MkdirAll(codexDir, 0o700)).To(Succeed())
			failRules := true
			applyFilePlan = func(plan FilePlan, beforeRename func(string) error) (string, error) {
				if failRules && filepath.Base(plan.Path) == "devex.rules" {
					return "", fmt.Errorf("injected write failure")
				}
				return ApplyFilePlan(plan, beforeRename)
			}
			DeferCleanup(func() { applyFilePlan = ApplyFilePlan })

			codexSpec := Spec{
				Agents: []AgentSpec{{
					Name:            AgentCodex,
					AllowedCommands: []string{"git status"},
					MCPServers: []MCPServerSpec{{
						Name:      "github",
						Transport: MCPTransportHTTP,
						URL:       "https://api.githubcopilot.com/mcp/",
					}},
				}},
			}
			_, err := runPlugin(envCodex, "apply", codexSpec)
			Expect(err).To(HaveOccurred())
			// config.toml was written before rules/devex.rules failed.
			writtenCodex, err := os.ReadFile(filepath.Join(codexDir, "config.toml"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(writtenCodex)).To(ContainSubstring("[mcp_servers.github]"))

			// Stop failing and remove github from spec: github must be removed because config.toml succeeded!
			failRules = false
			_, err = runPlugin(envCodex, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			codexData, err := os.ReadFile(filepath.Join(codexDir, "config.toml"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(codexData)).NotTo(ContainSubstring("[mcp_servers.github]"))

			// Part B: Claude writes settings.json, succeeds adding "first", then fails adding "second".
			claudeEnv, calls := newFakeClaudeEnv(home, nil, "claude")
			origRun := claudeEnv.RunCommand
			failSecond := true
			claudeEnv.RunCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if failSecond && len(args) >= 5 && args[1] == "add-json" && args[4] == "second" {
					return []byte("boom"), fmt.Errorf("exit status 1")
				}
				return origRun(ctx, name, args...)
			}

			claudeSpec := Spec{
				Agents: []AgentSpec{{
					Name:            AgentClaude,
					AllowedCommands: []string{"go test"},
					MCPServers: []MCPServerSpec{
						{Name: "first", Transport: MCPTransportStdio, Command: "first-mcp"},
						{Name: "second", Transport: MCPTransportStdio, Command: "second-mcp"},
					},
				}},
			}
			_, err = runPlugin(claudeEnv, "apply", claudeSpec)
			Expect(err).To(HaveOccurred())

			// Now drop both permission and MCP server: both settings.json allow rule and "first" must be removed.
			failSecond = false
			*calls = nil
			_, err = runPlugin(claudeEnv, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).NotTo(HaveOccurred())
			settingsData, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(settingsData)).NotTo(ContainSubstring("go test"))
			Expect(*calls).To(HaveLen(1))
			Expect((*calls)[0].Args).To(Equal([]string{"mcp", "remove", "--scope", "user", "first"}))
		})

		It("supports OpenCode v2 mcp.servers layout with disabled field and rejects unmanaged conflicts in non-target opencode.json", func() {
			env := newTestEnv(home, nil, "opencode")
			openCodeDir := filepath.Join(home, ".config", "opencode")
			Expect(os.MkdirAll(openCodeDir, 0o700)).To(Succeed())
			jsonPath := filepath.Join(openCodeDir, "opencode.json")

			// Part A: v2 layout with mcp.servers object.
			Expect(os.WriteFile(jsonPath, []byte(`{
  "mcp": {
    "servers": {
      "existing": {
        "type": "local",
        "command": ["keep-me"],
        "disabled": false
      }
    }
  }
}
`), 0o600)).To(Succeed())

			v2Spec := Spec{
				Agents: []AgentSpec{{
					Name: AgentOpenCode,
					MCPServers: []MCPServerSpec{
						{
							Name:      "github",
							Transport: MCPTransportHTTP,
							URL:       "https://api.githubcopilot.com/mcp/",
							Headers:   map[string]string{"Authorization": "Bearer ${env:GITHUB_TOKEN}"},
						},
						{
							Name:      "fs",
							Transport: MCPTransportStdio,
							Command:   "npx",
							Args:      []string{"-y", "fs-server"},
							Env:       map[string]string{"TOKEN": "${env:TOKEN}"},
						},
					},
				}},
			}
			_, err := runPlugin(env, "apply", v2Spec)
			Expect(err).NotTo(HaveOccurred())

			rawV2, err := os.ReadFile(jsonPath)
			Expect(err).NotTo(HaveOccurred())
			var parsed map[string]any
			Expect(json.Unmarshal(rawV2, &parsed)).To(Succeed())
			mcpObj, ok := parsed["mcp"].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(mcpObj).NotTo(HaveKey("github"))
			serversObj, ok := mcpObj["servers"].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(serversObj).To(HaveKey("existing"))
			Expect(serversObj).To(HaveKey("github"))
			Expect(serversObj).To(HaveKey("fs"))
			ghObj := serversObj["github"].(map[string]any)
			Expect(ghObj).To(HaveKeyWithValue("disabled", false))
			Expect(ghObj).NotTo(HaveKey("enabled"))
			fsObj := serversObj["fs"].(map[string]any)
			Expect(fsObj).To(HaveKeyWithValue("disabled", false))
			Expect(fsObj).NotTo(HaveKey("enabled"))

			// Re-apply is idempotent.
			reapplyOut, err := runPlugin(env, "apply", v2Spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(reapplyOut).To(ContainSubstring("unchanged: " + jsonPath))

			// Removing managed servers keeps "existing" under mcp.servers.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})
			Expect(err).NotTo(HaveOccurred())
			rawAfterRemove, err := os.ReadFile(jsonPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(rawAfterRemove)).To(ContainSubstring(`"existing"`))
			Expect(string(rawAfterRemove)).NotTo(ContainSubstring(`"github"`))

			// Part B: both opencode.json and opencode.jsonc exist; desired server exists unmanaged in opencode.json.
			jsoncPath := filepath.Join(openCodeDir, "opencode.jsonc")
			Expect(os.WriteFile(jsoncPath, []byte("{\n  \"model\": \"anthropic/claude\"\n}\n"), 0o600)).To(Succeed())
			_, err = runPlugin(env, "apply", Spec{
				Agents: []AgentSpec{{
					Name: AgentOpenCode,
					MCPServers: []MCPServerSpec{{
						Name:      "existing",
						Transport: MCPTransportStdio,
						Command:   "other-cmd",
					}},
				}},
			})
			Expect(err).To(MatchError(And(
				ContainSubstring("existing"),
				ContainSubstring("opencode.json"),
			)))
		})

		It("redacts secret CLI flag values passed as separate array elements in TOML and multiline JSON diffs", func() {
			tomlInput := strings.Join([]string{
				"[mcp_servers.cli]",
				`command = "mcp"`,
				`args = ["--token", "toml-split-secret", "--api-key=toml-eq-secret", "--secret", "${env:SAFE_REF}"]`,
				"",
			}, "\n")
			redactedTOML := redactDiffContentFor(tomlInput, diffKindTOML, AgentCodex)
			Expect(redactedTOML).NotTo(ContainSubstring("toml-split-secret"))
			Expect(redactedTOML).NotTo(ContainSubstring("toml-eq-secret"))
			Expect(redactedTOML).NotTo(ContainSubstring("${env:SAFE_REF}"))
			Expect(redactedTOML).To(ContainSubstring(`args = ["--token", "***", "--api-key=***", "--secret", "***"]`))

			jsonInput := `{
  "mcpServers": {
    "cli": {
      "command": "mcp",
      "args": [
        "--token",
        "json-next-line-secret",
        "--password",
        "${SAFE_PASS}"
      ]
    }
  }
}
`
			redactedJSON := redactDiffContentFor(jsonInput, diffKindJSON, AgentClaude)
			Expect(redactedJSON).NotTo(ContainSubstring("json-next-line-secret"))
			Expect(redactedJSON).To(ContainSubstring("\"--token\",\n        \"***\","))
			Expect(redactedJSON).To(ContainSubstring(`"${SAFE_PASS}"`))

			jsoncInput := "{\n  \"mcp\": {\"cli\": {\"command\": [\"mcp\", \"--token\", // the token\n    /* inline */ \"jsonc-comment-secret\"]}},\n}\n"
			redactedJSONC := redactDiffContentFor(jsoncInput, diffKindJSON, AgentOpenCode)
			Expect(redactedJSONC).NotTo(ContainSubstring("jsonc-comment-secret"))
			Expect(redactedJSONC).To(ContainSubstring("// the token"))

			hashComment := "{\n  \"mcp\": {\"cli\": {/* see #123 */ \"command\": [\"mcp\", \"--token\", \"jsonc-hash-secret\"]}},\n}\n"
			Expect(redactDiffContentFor(hashComment, diffKindJSON, AgentOpenCode)).NotTo(ContainSubstring("jsonc-hash-secret"))

			// Markdown keeps plain-text scanning: a URL's `//` or prose `/* */`
			// must not hide a split flag value.
			markdown := "See https://example.com/docs: `[\"--token\", \"md-split-secret\"]`\n"
			Expect(redactDiffContentFor(markdown, diffKindPlain, AgentClaude)).NotTo(ContainSubstring("md-split-secret"))

			bearerArg := `args = ["-H", "Authorization: Bearer json-bearer-secret"]`
			Expect(redactDiffContentFor(bearerArg, diffKindPlain, AgentCodex)).To(Equal(`args = ["-H", "Authorization: Bearer ***"]`))
		})

		It("redacts secret arg values when the flag is an escaped multiline TOML string", func() {
			input := strings.Join([]string{
				"[mcp_servers.cli]",
				`command = "mcp"`,
				`args = ["""--tok\u0065n""", "multiline-flag-secret", """--api-\`,
				`key""", "line-cont-flag-secret", """--tok\x65n""", "hex-flag-secret"]`,
				"",
			}, "\n")
			redacted := redactDiffContentFor(input, diffKindTOML, AgentCodex)
			Expect(redacted).NotTo(ContainSubstring("multiline-flag-secret"))
			Expect(redacted).NotTo(ContainSubstring("line-cont-flag-secret"))
			Expect(redacted).NotTo(ContainSubstring("hex-flag-secret"))
			Expect(redacted).To(ContainSubstring(`"""--tok\u0065n""", "***"`))
			Expect(redacted).To(ContainSubstring(`key""", "***"`))
			Expect(redacted).To(ContainSubstring(`"""--tok\x65n""", "***"`))
		})

		It("keeps split flag redaction working for escaped single-line basic string flags", func() {
			input := strings.Join([]string{
				"[mcp_servers.cli]",
				`command = "mcp"`,
				`args = ["--tok\u0065n", "escaped-basic-flag-secret", "--tok\x65n", "hex-basic-flag-secret"]`,
				"",
			}, "\n")
			redacted := redactDiffContentFor(input, diffKindTOML, AgentCodex)
			Expect(redacted).NotTo(ContainSubstring("escaped-basic-flag-secret"))
			Expect(redacted).NotTo(ContainSubstring("hex-basic-flag-secret"))
			Expect(redacted).To(ContainSubstring(`args = ["--tok\u0065n", "***", "--tok\x65n", "***"]`))
		})

		It("redacts Cookie header values in multiline basic and literal TOML strings on one line and across lines in inline and standard tables", func() {
			input := strings.Join([]string{
				"[mcp_servers.inline_one]",
				`http_headers = { Cookie = """session=inline-basic-one""", X-Org = "acme" }`,
				"",
				"[mcp_servers.inline_lit_one]",
				`http_headers = { Cookie = '''session=inline-lit-one''' }`,
				"",
				"[mcp_servers.inline_multi]",
				`http_headers = { Cookie = """`,
				`session=inline-basic-multi`,
				`""", Authorization = '''`,
				`Basic inline-lit-multi`,
				`''' }`,
				"",
				"[mcp_servers.tbl_one.http_headers]",
				`Cookie = """session=tbl-basic-one""""`,
				`X-Token = '''tbl-lit-one'''''`,
				"",
				"[mcp_servers.tbl_multi.http_headers]",
				`Cookie = """`,
				`session=tbl-basic-multi`,
				`"""`,
				`Proxy-Authorization = '''`,
				`Basic tbl-lit-multi`,
				`'''`,
				"",
			}, "\n")
			redacted := redactDiffContentFor(input, diffKindTOML, AgentCodex)
			for _, leaked := range []string{
				"inline-basic-one",
				"inline-lit-one",
				"inline-basic-multi",
				"inline-lit-multi",
				"tbl-basic-one",
				"tbl-lit-one",
				"tbl-basic-multi",
				"tbl-lit-multi",
			} {
				Expect(redacted).NotTo(ContainSubstring(leaked))
			}
			Expect(redacted).To(ContainSubstring(`Cookie = """***"""`))
			Expect(redacted).To(ContainSubstring(`Cookie = '''***'''`))
			Expect(redacted).To(ContainSubstring(`X-Org = "acme"`))
		})

		It("redacts Cookie header lines inside multiline TOML strings", func() {
			input := strings.Join([]string{
				"[mcp_servers.raw_headers]",
				`command = "curl"`,
				`headers_blob = """`,
				`X-Org: acme`,
				`Cookie: session=blob-cookie-secret`,
				`"""`,
				`lit_blob = '''`,
				`Cookie: session=lit-blob-secret`,
				`'''`,
				`args = ["-H", """`,
				`Cookie: session=arg-cookie-secret`,
				`"""]`,
				"",
			}, "\n")
			redacted := redactDiffContentFor(input, diffKindTOML, AgentCodex)
			Expect(redacted).NotTo(ContainSubstring("blob-cookie-secret"))
			Expect(redacted).NotTo(ContainSubstring("lit-blob-secret"))
			Expect(redacted).NotTo(ContainSubstring("arg-cookie-secret"))
			Expect(redacted).To(ContainSubstring("X-Org: acme\nCookie: ***\n"))
		})

		It("redacts escaped TOML keys, escaped token-shaped values, escaped URL credentials, and escaped equals flags", func() {
			input := strings.Join([]string{
				`mcp_servers.env_http_headers.http_headers."Cook\u0069e" = "server-name-cookie-secret"`,
				"[mcp_servers.escaped]",
				`command = "mcp"`,
				`args = ["--token\u003descaped-eq-secret", "--token\u003dleft=right-secret", "gh\u0070_argEscaped123456"]`,
				`url = "https://user:pass\u0040api.example.com/mcp"`,
				`backup_url = "https://api.example.com/mcp?api_key\u003descaped-query-secret"`,
				`note_esc = "\egh\x70_ctrlHex123456"`,
				`note_cont = """ghp_\`,
				`contSecret123456"""`,
				`note_bearer = """Bearer`,
				`multiline-bearer-secret"""`,
				`note_bearer_cont = """Bearer \`,
				`cont-bearer-secret"""`,
				`note_cookie_cont = """Cookie: \`,
				`cont-cookie-secret"""`,
				`pct_multi_url = """`,
				`https://api.example.com/mcp?%74oken=pct-multi-secret"""`,
				`pct_url = "https://api.example.com/mcp?%74oken=pct-query-secret with space"`,
				`rel_url = "/mcp?%74oken=pct-relative-secret"`,
				`mcp_servers.escaped.http_headers."Cook\x69e" = "dotted-escaped-cookie-secret"`,
				"",
				"[mcp_servers.escaped.http_headers]",
				`"C\u006fokie" = "escaped-key-cookie-secret"`,
				"",
			}, "\n")
			var parsed map[string]any
			_, err := toml.Decode(input, &parsed)
			Expect(err).NotTo(HaveOccurred())
			Expect(scanCodexMCPServers("config.toml", parsed)).To(ContainElements(
				ContainSubstring(`"env_http_headers" field http_headers.Cookie`),
				ContainSubstring(`"escaped" field http_headers.Cookie`),
				ContainSubstring(`"escaped" field args[2]`),
			))

			redacted := redactDiffContentFor(input, diffKindTOML, AgentCodex)
			for _, leaked := range []string{
				"escaped-eq-secret",
				"left=right-secret",
				"argEscaped123456",
				"user:pass",
				"escaped-query-secret",
				"ctrlHex123456",
				"contSecret123456",
				"multiline-bearer-secret",
				"cont-bearer-secret",
				"cont-cookie-secret",
				"pct-query-secret",
				"pct-multi-secret",
				"pct-relative-secret",
				"server-name-cookie-secret",
				"dotted-escaped-cookie-secret",
				"escaped-key-cookie-secret",
			} {
				Expect(redacted).NotTo(ContainSubstring(leaked))
			}
			Expect(redacted).To(ContainSubstring(`args = ["***", "***", "***"]`))
			Expect(redacted).To(ContainSubstring(`"C\u006fokie" = "***"`))
		})

		It("keeps Codex env_http_headers names, non-scanned env refs, and ordinary multiline text visible in TOML diffs while hiding unexpanded refs in scanned fields", func() {
			input := strings.Join([]string{
				"[mcp_servers.safe]",
				`url = "https://api.example.com/mcp"`,
				`bearer_token_env_var = "GITHUB_TOKEN"`,
				`env_vars = ["GITHUB_TOKEN", "OPENAI_API_KEY"]`,
				`env_http_headers = { Cookie = "SESSION_COOKIE_VAR", Authorization = "API_TOKEN_VAR" }`,
				`args = ["--token", "${env:SAFE_ARG_TOKEN}"]`,
				`description = """`,
				`Line one of ordinary prose.`,
				`Line two stays readable.`,
				`"""`,
				`prose_note = """`,
				`Keep this opening line.`,
				`Embedded token ghp_onlyThisToken12345 here.`,
				`Keep this closing line.`,
				`"""`,
				"",
				"[mcp_servers.safe.http_headers]",
				`Authorization = """Bearer ${env:SAFE_BEARER_VAR}"""`,
				`Cookie = "${env:SAFE_COOKIE_VAR}"`,
				"",
				"[other]",
				`TOKEN = "${env:SAFE_NON_SCANNED_VAR}"`,
				"",
			}, "\n")
			redacted := redactDiffContentFor(input, diffKindTOML, AgentCodex)
			Expect(redacted).To(ContainSubstring(`bearer_token_env_var = "GITHUB_TOKEN"`))
			Expect(redacted).To(ContainSubstring(`env_vars = ["GITHUB_TOKEN", "OPENAI_API_KEY"]`))
			Expect(redacted).To(ContainSubstring(`Cookie = "SESSION_COOKIE_VAR"`))
			Expect(redacted).To(ContainSubstring(`Authorization = "API_TOKEN_VAR"`))
			Expect(redacted).To(ContainSubstring(`TOKEN = "${env:SAFE_NON_SCANNED_VAR}"`))
			Expect(redacted).NotTo(ContainSubstring("SAFE_ARG_TOKEN"))
			Expect(redacted).NotTo(ContainSubstring("SAFE_BEARER_VAR"))
			Expect(redacted).NotTo(ContainSubstring("SAFE_COOKIE_VAR"))
			Expect(redacted).To(ContainSubstring("Line one of ordinary prose."))
			Expect(redacted).To(ContainSubstring("Line two stays readable."))
			Expect(redacted).To(ContainSubstring("Keep this opening line."))
			Expect(redacted).To(ContainSubstring("Embedded token *** here."))
			Expect(redacted).To(ContainSubstring("Keep this closing line."))
			Expect(redacted).NotTo(ContainSubstring("ghp_onlyThisToken12345"))
		})

		It("redacts multiline and escaped TOML secrets after comments with quotes in a CRLF file", func() {
			input := strings.Join([]string{
				`# Don't "break" on """triple""" or '''literal''' quotes in comments`,
				"[mcp_servers.crlf]",
				`args = [ # it's the token`,
				`  """--tok\u0065n""", "crlf-arg-secret"]`,
				"[mcp_servers.crlf.http_headers]",
				`Cookie = """`,
				`session=crlf-cookie-secret`,
				`"""`,
				"",
			}, "\r\n")
			redacted := redactDiffContentFor(input, diffKindTOML, AgentCodex)
			Expect(redacted).NotTo(ContainSubstring("crlf-cookie-secret"))
			Expect(redacted).To(ContainSubstring(`Cookie = """***"""`))
			Expect(redacted).To(ContainSubstring(`"""--tok\u0065n""", "***"`))
		})

		It("redacts escaped JSON and JSONC secrets matching issue #1341", func() {
			input := `{"headers":{"\u0043ookie":"LEAK1"},"env":{"A":"gh\u0070_LEAK223456"},"url":"https://h/?%74oken=LEAK3","args":["--token\u003dLEAK4","-H","Cookie: s=LEAK5"]}`
			for _, agent := range []string{AgentClaude, AgentGemini, AgentOpenCode} {
				redacted := redactDiffContentFor(input, diffKindJSON, agent)
				for _, leak := range []string{"LEAK1", "LEAK223456", "LEAK3", "LEAK4", "LEAK5"} {
					Expect(redacted).NotTo(ContainSubstring(leak), "agent=%s redacted=%s", agent, redacted)
				}
				Expect(redacted).To(ContainSubstring(`"-H"`))
			}

			// JSON-specific escapes (`\/` and UTF-16 surrogate pairs) and JSONC comments/trailing commas.
			jsonc := `{
  // Bearer comment-secret-999
  "headers": {
    "\u0043ookie": "surrogate-\uD83D\uDE00-LEAK6",
  },
  "url": "https:\/\/user:LEAK7@h\/?%74oken=LEAK8",
}`
			redacted := redactDiffContentFor(jsonc, diffKindJSON, AgentOpenCode)
			for _, leak := range []string{"comment-secret-999", "LEAK6", "LEAK7", "LEAK8"} {
				Expect(redacted).NotTo(ContainSubstring(leak))
			}
		})

		It("keeps Codex env_http_headers and bearer_token_env_var names visible in every TOML form while redacting non-exempt keys matching issue #1342", func() {
			visibleInput := strings.Join([]string{
				"[mcp_servers.x.env_http_headers]",
				`Authorization = "MY_TOKEN_VAR"`,
				"[mcp_servers.y]",
				`env_http_headers = { Authorization = "MY_INLINE_VAR" }`,
				`bearer_token_env_var = "MY_BEARER_VAR"`,
				"[mcp_servers]",
				`z = { env_http_headers = { Authorization = "MY_WHOLE_SRV_VAR" }, bearer_token_env_var = "MY_WHOLE_BEARER" }`,
				"[model_providers.openai.env_http_headers]",
				`Authorization = "MY_PROVIDER_VAR"`,
				"",
			}, "\n")
			redactedVisible := redactDiffContentFor(visibleInput, diffKindTOML, AgentCodex)
			for _, name := range []string{
				`Authorization = "MY_TOKEN_VAR"`,
				`Authorization = "MY_INLINE_VAR"`,
				`bearer_token_env_var = "MY_BEARER_VAR"`,
				`Authorization = "MY_WHOLE_SRV_VAR"`,
				`bearer_token_env_var = "MY_WHOLE_BEARER"`,
				`Authorization = "MY_PROVIDER_VAR"`,
			} {
				Expect(redactedVisible).To(ContainSubstring(name))
			}

			wholeInlineRoot := `mcp_servers = { z = { env_http_headers = { Authorization = "MY_ROOT_INLINE_VAR" }, bearer_token_env_var = "MY_ROOT_BEARER" } }` + "\n"
			redactedRoot := redactDiffContentFor(wholeInlineRoot, diffKindTOML, AgentCodex)
			Expect(redactedRoot).To(ContainSubstring("MY_ROOT_INLINE_VAR"))
			Expect(redactedRoot).To(ContainSubstring("MY_ROOT_BEARER"))

			// Related over-broad exemptions: literal env/http_headers keys named bearer_token_env_var,
			// non-server tables named env_http_headers, prefix-collision keys, and token-shaped values
			// inside exempt paths must still be redacted.
			redactedBad := redactDiffContentFor(strings.Join([]string{
				"[mcp_servers.x.env]",
				`bearer_token_env_var = "LEAK_ENV_BEARER"`,
				"[mcp_servers.x.http_headers]",
				`bearer_token_env_var = "LEAK_HDR_BEARER"`,
				"[mcp_servers.x.env_http_headers]",
				`Authorization = "ghp_LEAK_TOKEN_SHAPE"`,
				"[env_http_headers]",
				`Authorization = "LEAK_ROOT_TBL"`,
				"[mcp_servers.env_http_headers.http_headers]",
				`Authorization = "LEAK_SRV_NAMED_EHH"`,
				"[other]",
				`env_vars_TOKEN = "LEAK_PREFIX_ENVVARS"`,
				`bearer_token_env_varX = "LEAK_PREFIX_BEARER"`,
				"",
			}, "\n"), diffKindTOML, AgentCodex)
			for _, leak := range []string{
				"LEAK_ENV_BEARER",
				"LEAK_HDR_BEARER",
				"LEAK_TOKEN_SHAPE",
				"LEAK_ROOT_TBL",
				"LEAK_SRV_NAMED_EHH",
				"LEAK_PREFIX_ENVVARS",
				"LEAK_PREFIX_BEARER",
			} {
				Expect(redactedBad).NotTo(ContainSubstring(leak))
			}
		})

		It("redacts $NAME and %NAME% values in Codex TOML while keeping them visible for Gemini matching issue #1347", func() {
			codexInput := strings.Join([]string{
				`env = { TOKEN = "$ecretPass1", A = "b" }`,
				`args = ["--token", "$ecretPass2", "--api-key", "%ecretPass3%", "--secret", "${ecretPass4}", "--password", "{env:ecretPass5}"]`,
				`http_headers = { Authorization = "Bearer $ecretPass6", Cookie = "%ecretPass7%" }`,
				`url = "https://h/?token=$ecretPass8&api_key=%ecretPass9%"`,
				"",
			}, "\n")
			redactedCodex := redactDiffContentFor(codexInput, diffKindTOML, AgentCodex)
			for _, leak := range []string{
				"$ecretPass1",
				"$ecretPass2",
				"%ecretPass3%",
				"${ecretPass4}",
				"{env:ecretPass5}",
				"$ecretPass6",
				"%ecretPass7%",
				"$ecretPass8",
				"%ecretPass9%",
			} {
				Expect(redactedCodex).NotTo(ContainSubstring(leak))
			}
			Expect(redactedCodex).To(ContainSubstring(`A = "b"`))

			geminiInput := `{
  "mcpServers": {
    "s": {
      "env": { "TOKEN": "$SAFE_GEMINI_1", "API_KEY": "%SAFE_GEMINI_2%", "SECRET": "${SAFE_GEMINI_3}" },
      "headers": { "Authorization": "Bearer $SAFE_GEMINI_4", "Cookie": "%SAFE_GEMINI_5%" },
      "args": ["--token", "$SAFE_GEMINI_6", "--api-key=%SAFE_GEMINI_7%"],
      "httpUrl": "https://h/?token=$SAFE_GEMINI_8&api_key=%SAFE_GEMINI_9%"
    }
  }
}`
			redactedGemini := redactDiffContentFor(geminiInput, diffKindJSON, AgentGemini)
			for _, safe := range []string{
				"$SAFE_GEMINI_1",
				"%SAFE_GEMINI_2%",
				"${SAFE_GEMINI_3}",
				"Bearer $SAFE_GEMINI_4",
				"%SAFE_GEMINI_5%",
				"$SAFE_GEMINI_6",
				"--api-key=%SAFE_GEMINI_7%",
				"$SAFE_GEMINI_8",
				"%SAFE_GEMINI_9%",
			} {
				Expect(redactedGemini).To(ContainSubstring(safe))
			}
		})

		It("judges URL query values and references as the scanner does", func() {
			// A query name that itself looks like a token must not shield its value.
			shielded := "[mcp_servers.s]\nurl = \"https://h/mcp?ghp_name_TOKEN%30=QUERY_LEAK a\"\n"
			Expect(redactDiffContentFor(shielded, diffKindTOML, AgentCodex)).NotTo(ContainSubstring("QUERY_LEAK"))

			for _, tc := range []struct {
				agent string
				kind  diffFileKind
				doc   string
			}{
				{AgentOpenCode, diffKindJSON, `{"mcp":{"s":{"url":"https://h/mcp?token=%7Benv%3ASAFE%7D&api_key={env:SAFE}#keep"}}}`},
				{AgentOpenCode, diffKindJSON, `{"mcp":{"servers":{"s":{"headers":{"Authorization":"Bearer {env:SAFE}"}}}}}`},
				{AgentCodex, diffKindTOML, "[mcp_servers.s.http_headers]\nX-Example = \"Bearer ${env:SAFE}\"\n"},
				{AgentCodex, diffKindTOML, "[model_providers.p.http_headers]\nAuthorization = \"${env:SAFE}\"\n"},
				{AgentCodex, diffKindPlain, "`\"Authorization\": \"bearer ${env:SAFE}\"` and `--token=${SAFE}`\n"},
			} {
				Expect(redactDiffContentFor(tc.doc, tc.kind, tc.agent)).To(Equal(tc.doc))
			}
			secret := `{"mcp":{"s":{"url":"https://h/mcp?token=QUERY_LEAK&a=b#keep"}}}`
			Expect(redactDiffContentFor(secret, diffKindJSON, AgentOpenCode)).To(Equal(`{"mcp":{"s":{"url":"https://h/mcp?token=***&a=b#keep"}}}`))
		})

		It("redacts escaped JSON secrets end-to-end in diff output while leaving unmanaged files verbatim on apply", func() {
			env := newTestEnv(home, nil, "gemini")
			settingsPath := filepath.Join(home, ".gemini", "settings.json")
			Expect(os.MkdirAll(filepath.Dir(settingsPath), 0o700)).To(Succeed())

			initial := `{
  "mcpServers": {
    "user-escaped": {
      "command": "mcp",
      "args": ["--token\u003dJSON_ARG_LEAK_1", "-H", "Cookie: s=JSON_COOKIE_ARG_2"],
      "env": {
        "NOTE": "gh\u0070_JSON_ENV_LEAK_3",
        "SAFE_TOKEN": "$KEEP_GEMINI_REF"
      },
      "httpUrl": "https://h/?%74oken=JSON_QUERY_LEAK_4",
      "headers": {
        "\u0043ookie": "JSON_HDR_LEAK_5",
        "Authorization": "Bearer ${KEEP_GEMINI_BRACE}"
      }
    }
  }
}
`
			Expect(os.WriteFile(settingsPath, []byte(initial), 0o600)).To(Succeed())

			spec := Spec{
				Agents: []AgentSpec{{
					Name:  AgentGemini,
					Model: "gemini-2.5-pro",
					MCPServers: []MCPServerSpec{{
						Name:      "devex",
						Transport: MCPTransportStdio,
						Command:   "devex",
						Args:      []string{"mcp", "serve"},
					}},
				}},
			}

			diffOut, err := runPlugin(env, "diff", spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(diffOut).To(ContainSubstring(`warning: gemini MCP server "user-escaped" field args[0]`))
			Expect(diffOut).To(ContainSubstring(`warning: gemini MCP server "user-escaped" field env.NOTE`))
			Expect(diffOut).To(ContainSubstring(`warning: gemini MCP server "user-escaped" field httpUrl.query.token`))
			Expect(diffOut).To(ContainSubstring(`warning: gemini MCP server "user-escaped" field headers.Cookie`))
			for _, leak := range []string{
				"JSON_ARG_LEAK_1",
				"JSON_COOKIE_ARG_2",
				"JSON_ENV_LEAK_3",
				"JSON_QUERY_LEAK_4",
				"JSON_HDR_LEAK_5",
			} {
				Expect(diffOut).NotTo(ContainSubstring(leak))
			}
			Expect(diffOut).To(ContainSubstring("$KEEP_GEMINI_REF"))
			Expect(diffOut).To(ContainSubstring("Bearer ${KEEP_GEMINI_BRACE}"))

			_, err = runPlugin(env, "apply", spec)
			Expect(err).NotTo(HaveOccurred())
			written, err := os.ReadFile(settingsPath)
			Expect(err).NotTo(HaveOccurred())
			for _, rawSecret := range []string{
				`--token\u003dJSON_ARG_LEAK_1`,
				`Cookie: s=JSON_COOKIE_ARG_2`,
				`gh\u0070_JSON_ENV_LEAK_3`,
				`%74oken=JSON_QUERY_LEAK_4`,
				`JSON_HDR_LEAK_5`,
			} {
				Expect(string(written)).To(ContainSubstring(rawSecret))
			}
			Expect(string(written)).NotTo(ContainSubstring("***"))
		})

		It("achieves scanner-redaction parity across Codex TOML and Claude, Gemini, and OpenCode JSON/JSONC", func() {
			type parityVal struct {
				name       string
				decoded    string
				tomlRaw    string // raw TOML literal (quoted)
				jsonRaw    string // raw JSON string (quoted)
				marker     string
				literalStr string // raw TOML single-quoted literal string (optional)
				multiStr   string // raw TOML multiline basic string (optional)
			}
			qJSON := func(s string) string {
				b, _ := json.Marshal(s)
				return string(b)
			}
			makeVals := func(prefix string) []parityVal {
				id := 0
				nextMark := func() string {
					id++
					return fmt.Sprintf("%sM%03d", prefix, id)
				}
				mk := func(name, s string) parityVal {
					m := nextMark()
					v := strings.ReplaceAll(s, "MARK", m)
					pv := parityVal{
						name:    name,
						decoded: v,
						tomlRaw: tomlQuoteString(v),
						jsonRaw: qJSON(v),
						marker:  m,
					}
					if !strings.ContainsAny(v, "'\r\n") {
						pv.literalStr = "'" + v + "'"
					}
					if !strings.Contains(v, `"""`) && !strings.HasSuffix(v, `"`) && !strings.HasSuffix(v, `\`) {
						esc := strings.TrimPrefix(strings.TrimSuffix(tomlQuoteString(v), `"`), `"`)
						pv.multiStr = `"""` + "\n" + esc + `"""`
					}
					return pv
				}
				vals := []parityVal{
					mk("literal", "lit_MARK"),
					mk("token_shape", "ghp_MARK1234"),
					mk("bearer_lit", "Bearer MARK"),
					mk("bearer_lower_brace", "bearer ${MARK}"),
					mk("ref_claude", "${MARK}"),
					mk("ref_claude_empty_def", "${MARK:-}"),
					mk("ref_gemini_dollar", "$MARK"),
					mk("ref_gemini_pct", "%MARK%"),
					mk("ref_opencode", "{env:MARK}"),
					mk("ref_devex", "${env:MARK}"),
					mk("bearer_claude", "Bearer ${MARK}"),
					mk("bearer_gemini_dollar", "Bearer $MARK"),
					mk("bearer_gemini_pct", "Bearer %MARK%"),
					mk("bearer_opencode", "Bearer {env:MARK}"),
					mk("bearer_devex", "Bearer ${env:MARK}"),
					mk("comma_inside", "Bearer pre,MARK"),
					mk("brace_inside", "Bearer pre}MARK"),
					mk("bracket_inside", "Bearer pre]MARK"),
					mk("at_inside", "pre@MARK"),
					mk("quote_inside", `Bearer pre"MARK`),
					mk("space_inside", "lit MARK tail"),
				}
				// Escaped token value (same escape works in both TOML basic and JSON strings).
				mEsc := nextMark()
				vals = append(vals, parityVal{
					name:    "escaped_token",
					decoded: "ghp_" + mEsc + "1234",
					tomlRaw: `"gh\u0070_` + mEsc + `1234"`,
					jsonRaw: `"gh\u0070_` + mEsc + `1234"`,
					marker:  mEsc,
				})
				return vals
			}

			type keySpec struct {
				name    string
				tomlKey string
				jsonKey string
			}
			keys := []keySpec{
				{name: "secret", tomlKey: "TOKEN", jsonKey: `"TOKEN"`},
				{name: "nonsecret", tomlKey: "NOTE", jsonKey: `"NOTE"`},
				{name: "escaped_cookie", tomlKey: `"Cook\u0069e"`, jsonKey: `"\u0043ookie"`},
				{name: "authorization", tomlKey: "Authorization", jsonKey: `"Authorization"`},
			}

			totalCases := 0
			flaggedCases := 0
			flaggedByAgent := map[string]int{}

			checkCodex := func(desc, doc, marker string) {
				totalCases++
				var parsed map[string]any
				_, err := toml.Decode(doc, &parsed)
				Expect(err).NotTo(HaveOccurred(), "invalid TOML for %s:\n%s", desc, doc)
				warnings := scanCodexMCPServers("config.toml", parsed)
				if len(warnings) == 0 {
					if strings.Contains(desc, "url_query") && strings.Contains(desc, "_gemini_pct") {
						return // The scanner skips a query it cannot decode; the diff still hides it.
					}
					Expect(redactDiffContentFor(doc, diffKindTOML, AgentCodex)).To(Equal(doc), "hidden without a warning: %s", desc)
				} else {
					flaggedCases++
					flaggedByAgent[AgentCodex]++
					redacted := redactDiffContentFor(doc, diffKindTOML, AgentCodex)
					Expect(redacted).NotTo(ContainSubstring(marker),
						"Codex scanner flagged (%v) but marker %q leaked in %s.\nINPUT:\n%s\nREDACTED:\n%s",
						warnings, marker, desc, doc, redacted)
				}
			}

			checkJSONAgent := func(agent, rootKey, desc, doc, marker string, jsonc bool) {
				totalCases++
				var (
					parsed *jsonObject
					err    error
				)
				if jsonc {
					_, parsed, err = parseJSONCObject([]byte(doc), "config.jsonc")
				} else {
					parsed, err = ParseJSONObject([]byte(doc), "config.json")
				}
				Expect(err).NotTo(HaveOccurred(), "invalid JSON for %s (%s):\n%s", agent, desc, doc)
				rawServers, ok := parsed.Get(rootKey)
				Expect(ok).To(BeTrue())
				warnings := scanJSONMCPServers(agent, "config.json", rawServers.(*jsonObject), nativeRefMatcher(agent))
				if len(warnings) == 0 {
					if strings.Contains(desc, "url_query") && strings.Contains(desc, "_gemini_pct") {
						return // The scanner skips a query it cannot decode; the diff still hides it.
					}
					Expect(redactDiffContentFor(doc, diffKindJSON, agent)).To(Equal(doc), "hidden without a warning: %s %s", agent, desc)
				} else {
					flaggedCases++
					flaggedByAgent[agent]++
					redacted := redactDiffContentFor(doc, diffKindJSON, agent)
					Expect(redacted).NotTo(ContainSubstring(marker),
						"%s scanner flagged (%v) but marker %q leaked in %s.\nINPUT:\n%s\nREDACTED:\n%s",
						agent, warnings, marker, desc, doc, redacted)
				}
			}

			// 1. Codex (TOML): locations x keys x values x layouts.
			codexVals := makeVals("CX")
			for _, loc := range []string{"env", "http_headers"} {
				for _, k := range keys {
					for _, v := range codexVals {
						checkCodex(fmt.Sprintf("toml/table/%s/%s/%s", loc, k.name, v.name),
							fmt.Sprintf("[mcp_servers.s.%s]\n%s = %s\n", loc, k.tomlKey, v.tomlRaw), v.marker)
						checkCodex(fmt.Sprintf("toml/dotted/%s/%s/%s", loc, k.name, v.name),
							fmt.Sprintf("mcp_servers.s.%s.%s = %s\n", loc, k.tomlKey, v.tomlRaw), v.marker)
						checkCodex(fmt.Sprintf("toml/inline/%s/%s/%s", loc, k.name, v.name),
							fmt.Sprintf("[mcp_servers.s]\n%s = { %s = %s }\n", loc, k.tomlKey, v.tomlRaw), v.marker)
						checkCodex(fmt.Sprintf("toml/whole_inline/%s/%s/%s", loc, k.name, v.name),
							fmt.Sprintf("mcp_servers = { s = { %s = { %s = %s } } }\n", loc, k.tomlKey, v.tomlRaw), v.marker)
						if v.multiStr != "" && k.name == "secret" {
							checkCodex(fmt.Sprintf("toml/multiline/%s/%s/%s", loc, k.name, v.name),
								fmt.Sprintf("[mcp_servers.s.%s]\n%s = %s\n", loc, k.tomlKey, v.multiStr), v.marker)
						}
						if v.literalStr != "" && k.name == "secret" {
							checkCodex(fmt.Sprintf("toml/literal/%s/%s/%s", loc, k.name, v.name),
								fmt.Sprintf("[mcp_servers.s.%s]\n%s = %s\n", loc, k.tomlKey, v.literalStr), v.marker)
						}
					}
				}
			}
			for _, v := range codexVals {
				checkCodex("toml/args_split/"+v.name,
					fmt.Sprintf("[mcp_servers.s]\nargs = [\"--token\", %s]\n", v.tomlRaw), v.marker)
				checkCodex("toml/args_plain/"+v.name,
					fmt.Sprintf("[mcp_servers.s]\nargs = [%s]\n", v.tomlRaw), v.marker)
				eqRaw := `"--token=` + strings.TrimPrefix(strings.TrimSuffix(v.tomlRaw, `"`), `"`) + `"`
				checkCodex("toml/args_eq/"+v.name,
					fmt.Sprintf("[mcp_servers.s]\nargs = [%s]\n", eqRaw), v.marker)
				escEqRaw := `"--token\u003d` + strings.TrimPrefix(strings.TrimSuffix(v.tomlRaw, `"`), `"`) + `"`
				checkCodex("toml/args_esc_eq/"+v.name,
					fmt.Sprintf("[mcp_servers.s]\nargs = [%s]\n", escEqRaw), v.marker)
				checkCodex("toml/url_query/"+v.name,
					fmt.Sprintf("[mcp_servers.s]\nurl = %s\n", tomlQuoteString("https://example.com/mcp?token="+v.decoded)), v.marker)
			}
			for _, rawURL := range []string{
				"https://u:URLMARK@example.com/mcp",
				"https://u:p@URLMARK@example.com/mcp",
				"https://example.com/mcp?%74oken=URLMARK",
				"https://example.com/mcp?x=gh%70_URLMARK1234",
			} {
				checkCodex("toml/url/"+rawURL, fmt.Sprintf("[mcp_servers.s]\nurl = %q\n", rawURL), "URLMARK")
			}

			// 2. JSON & JSONC agents (Claude, Gemini, OpenCode).
			type jsonAgentSpec struct {
				agent   string
				rootKey string
				envKey  string
				argKey  string
				urlKey  string
			}
			jsonAgents := []jsonAgentSpec{
				{AgentClaude, "mcpServers", "env", "args", "url"},
				{AgentGemini, "mcpServers", "env", "args", "httpUrl"},
				{AgentOpenCode, "mcp", "environment", "command", "url"},
			}
			for _, ja := range jsonAgents {
				vals := makeVals(strings.ToUpper(ja.agent[:2]))
				wrap := func(serverBody string, jsonc bool) string {
					if jsonc {
						return fmt.Sprintf("{\n  // agent config\n  %q: {\n    /* server */ \"s\": {\n      %s,\n    },\n  },\n}\n", ja.rootKey, serverBody)
					}
					return fmt.Sprintf("{%q:{\"s\":{%s}}}", ja.rootKey, serverBody)
				}
				for _, jsonc := range []bool{false, true} {
					fmtName := "json"
					if jsonc {
						fmtName = "jsonc"
					}
					for _, loc := range []string{ja.envKey, "headers"} {
						for _, k := range keys {
							for _, v := range vals {
								body := fmt.Sprintf("%q: {%s: %s}", loc, k.jsonKey, v.jsonRaw)
								checkJSONAgent(ja.agent, ja.rootKey, fmt.Sprintf("%s/%s/%s/%s", fmtName, loc, k.name, v.name),
									wrap(body, jsonc), v.marker, jsonc)
							}
						}
					}
					for _, v := range vals {
						checkJSONAgent(ja.agent, ja.rootKey, fmt.Sprintf("%s/%s_split/%s", fmtName, ja.argKey, v.name),
							wrap(fmt.Sprintf("%q: [\"mcp\", \"--token\", %s]", ja.argKey, v.jsonRaw), jsonc), v.marker, jsonc)
						checkJSONAgent(ja.agent, ja.rootKey, fmt.Sprintf("%s/%s_plain/%s", fmtName, ja.argKey, v.name),
							wrap(fmt.Sprintf("%q: [%s]", ja.argKey, v.jsonRaw), jsonc), v.marker, jsonc)
						eqJSON := `"--token=` + strings.TrimPrefix(strings.TrimSuffix(v.jsonRaw, `"`), `"`) + `"`
						checkJSONAgent(ja.agent, ja.rootKey, fmt.Sprintf("%s/%s_eq/%s", fmtName, ja.argKey, v.name),
							wrap(fmt.Sprintf("%q: [%s]", ja.argKey, eqJSON), jsonc), v.marker, jsonc)
						escEqJSON := `"--token\u003d` + strings.TrimPrefix(strings.TrimSuffix(v.jsonRaw, `"`), `"`) + `"`
						checkJSONAgent(ja.agent, ja.rootKey, fmt.Sprintf("%s/%s_esc_eq/%s", fmtName, ja.argKey, v.name),
							wrap(fmt.Sprintf("%q: [%s]", ja.argKey, escEqJSON), jsonc), v.marker, jsonc)
						checkJSONAgent(ja.agent, ja.rootKey, fmt.Sprintf("%s/url_query_val/%s", fmtName, v.name),
							wrap(fmt.Sprintf("%q: %s", ja.urlKey, qJSON("https://example.com/mcp?token="+v.decoded)), jsonc), v.marker, jsonc)
					}
					for _, rawURL := range []string{
						`"https://u:URLMARK@example.com/mcp"`,
						`"https:\/\/u:URLMARK@example.com\/mcp"`,
						`"https://example.com/mcp?%74oken=URLMARK"`,
					} {
						checkJSONAgent(ja.agent, ja.rootKey, fmtName+"/url/"+rawURL,
							wrap(fmt.Sprintf("%q: %s", ja.urlKey, rawURL), jsonc), "URLMARK", jsonc)
					}
				}
			}

			GinkgoWriter.Printf("parity cases: total=%d flagged=%d byAgent=%v\n", totalCases, flaggedCases, flaggedByAgent)
			// Non-vacuous check: every agent must have flagged cases.
			for _, agent := range []string{AgentCodex, AgentClaude, AgentGemini, AgentOpenCode} {
				Expect(flaggedByAgent[agent]).NotTo(BeZero(), "no flagged cases for %s", agent)
			}

			// TOML BOM, array-of-tables, inline tables inside arrays, and malformed fallback.
			bomAndNested := "\xef\xbb\xbf[[profiles]]\nitems = [{ TOKEN = \"BOM_NESTED_SECRET\" }]\n[mcp_servers.x.env_http_headers]\nAuthorization = \"BOM_KEEP_VAR\"\n"
			redactedBOM := redactDiffContentFor(bomAndNested, diffKindTOML, AgentCodex)
			Expect(redactedBOM).NotTo(ContainSubstring("BOM_NESTED_SECRET"))
			Expect(redactedBOM).To(ContainSubstring("BOM_KEEP_VAR"))
			Expect(redactDiffContentFor("{ broken json \"TOKEN\": \"FALLBACK_SECRET\"", diffKindJSON, AgentClaude)).NotTo(ContainSubstring("FALLBACK_SECRET"))
			Expect(redactDiffContentFor("[broken\nTOKEN = \"FALLBACK_TOML_SECRET\"", diffKindTOML, AgentCodex)).NotTo(ContainSubstring("FALLBACK_TOML_SECRET"))

			// Non-flagged values must stay visible.
			visibleChecks := []struct {
				agent string
				kind  diffFileKind
				doc   string
				keep  []string
			}{
				{
					agent: AgentClaude,
					kind:  diffKindJSON,
					doc:   `{"mcpServers":{"s":{"env":{"TOKEN":"${CLAUDE_TOK}","LOG_LEVEL":"info"},"headers":{"Authorization":"Bearer ${CLAUDE_AUTH}","X-Org":"acme"},"args":["--token","${CLAUDE_ARG}","--token=${CLAUDE_EQ}","--verbose"],"url":"https://api.example.com/mcp?token=${CLAUDE_Q}"}}}`,
					keep:  []string{"${CLAUDE_TOK}", "info", "Bearer ${CLAUDE_AUTH}", "acme", "${CLAUDE_ARG}", "--token=${CLAUDE_EQ}", "--verbose", "${CLAUDE_Q}"},
				},
				{
					agent: AgentGemini,
					kind:  diffKindJSON,
					doc:   `{"mcpServers":{"s":{"env":{"TOKEN":"$GEM_1","API_KEY":"%GEM_2%","SECRET":"${GEM_3}","LOG_LEVEL":"info"},"headers":{"Authorization":"Bearer $GEM_4"},"args":["--token","%GEM_5%"],"httpUrl":"https://api.example.com/mcp?token=$GEM_6"}}}`,
					keep:  []string{"$GEM_1", "%GEM_2%", "${GEM_3}", "info", "Bearer $GEM_4", "%GEM_5%", "$GEM_6"},
				},
				{
					agent: AgentOpenCode,
					kind:  diffKindJSON,
					doc:   "{\n  \"mcp\": {\n    \"s\": {\n      \"environment\": {\"TOKEN\": \"{env:OC_1}\", \"LOG_LEVEL\": \"info\"},\n      \"headers\": {\"Authorization\": \"Bearer {env:OC_2}\"},\n      \"command\": [\"mcp\", \"--token\", \"{env:OC_3}\", \"--token={env:OC_5}\"],\n      \"url\": \"https://api.example.com/mcp?token={env:OC_4}\",\n    },\n  },\n}\n",
					keep:  []string{"{env:OC_1}", "info", "Bearer {env:OC_2}", "{env:OC_3}", "--token={env:OC_5}", "{env:OC_4}"},
				},
				{
					agent: AgentCodex,
					kind:  diffKindTOML,
					doc: strings.Join([]string{
						"[mcp_servers.s]",
						`command = "mcp"`,
						`args = ["--verbose"]`,
						`env_vars = ["GITHUB_TOKEN"]`,
						`env = { LOG_LEVEL = "info" }`,
						`bearer_token_env_var = "CODEX_BEARER_VAR"`,
						"[mcp_servers.s.env_http_headers]",
						`Authorization = "CODEX_HDR_VAR"`,
						"[model_providers.p.env_http_headers]",
						`X-Api-Key = "CODEX_PROV_VAR"`,
						"",
					}, "\n"),
					keep: []string{"--verbose", "GITHUB_TOKEN", "info", "CODEX_BEARER_VAR", "CODEX_HDR_VAR", "CODEX_PROV_VAR"},
				},
			}
			for _, vc := range visibleChecks {
				redacted := redactDiffContentFor(vc.doc, vc.kind, vc.agent)
				for _, want := range vc.keep {
					Expect(redacted).To(ContainSubstring(want), "agent=%s redacted=%s", vc.agent, redacted)
				}
			}
		})

		It("redacts multiline and escaped Codex config.toml secrets end-to-end in diff output while printing warnings and leaving files untouched", func() {
			env := newTestEnv(home, nil, "codex")
			codexConfig := filepath.Join(home, ".codex", "config.toml")
			Expect(os.MkdirAll(filepath.Dir(codexConfig), 0o700)).To(Succeed())

			cookieSecret := "session=e2e-multiline-cookie-777"
			argSecret := "e2e-escaped-flag-secret-888"
			Expect(os.WriteFile(codexConfig, []byte(strings.Join([]string{
				`model = "gpt-4"`,
				"[mcp_servers.safe]",
				`bearer_token_env_var = "SAFE_TOKEN"`,
				`env_http_headers = { Cookie = "SAFE_COOKIE_VAR" }`,
				"[mcp_servers.leaky_args]",
				`command = "mcp"`,
				fmt.Sprintf(`args = ["""--tok\u0065n""", %q]`, argSecret),
				"[mcp_servers.leaky_cookie.http_headers]",
				`Cookie = """`,
				cookieSecret,
				`"""`,
				"",
			}, "\n")), 0o600)).To(Succeed())

			spec := Spec{
				Agents: []AgentSpec{{
					Name:  AgentCodex,
					Model: "gpt-5",
					MCPServers: []MCPServerSpec{{
						Name:      "devex",
						Transport: MCPTransportStdio,
						Command:   "devex",
						Args:      []string{"mcp", "serve"},
					}},
				}},
			}

			diffOut, err := runPlugin(env, "diff", spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(diffOut).To(ContainSubstring(`warning: codex MCP server "leaky_cookie" field http_headers.Cookie`))
			Expect(diffOut).To(ContainSubstring(`warning: codex MCP server "leaky_args" field args[1]`))
			Expect(diffOut).To(ContainSubstring(`Cookie = """***"""`))
			Expect(diffOut).To(ContainSubstring(`args = ["""--tok\u0065n""", "***"]`))
			Expect(diffOut).NotTo(ContainSubstring(cookieSecret))
			Expect(diffOut).NotTo(ContainSubstring(argSecret))
			Expect(diffOut).To(ContainSubstring(`bearer_token_env_var = "SAFE_TOKEN"`))
			Expect(diffOut).To(ContainSubstring(`Cookie = "SAFE_COOKIE_VAR"`))

			// Apply must write untouched unmanaged secrets verbatim, never "***".
			_, err = runPlugin(env, "apply", spec)
			Expect(err).NotTo(HaveOccurred())
			written, err := os.ReadFile(codexConfig)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(written)).To(ContainSubstring(cookieSecret))
			Expect(string(written)).To(ContainSubstring(argSecret))
			Expect(string(written)).NotTo(ContainSubstring("***"))
		})

		It("keys MCP ownership by resolved symlink destination so retargeting a symlinked config.toml reports conflict and does not delete unmanaged servers", func() {
			env := newTestEnv(home, nil, "codex")
			codexDir := filepath.Join(home, ".codex")
			Expect(os.MkdirAll(codexDir, 0o700)).To(Succeed())

			fileA := filepath.Join(home, "dotfiles-a.toml")
			fileB := filepath.Join(home, "dotfiles-b.toml")
			Expect(os.WriteFile(fileA, []byte(""), 0o600)).To(Succeed())
			Expect(os.WriteFile(fileB, []byte("[mcp_servers.shared]\ncommand = \"unmanaged-b\"\n"), 0o600)).To(Succeed())

			configLink := filepath.Join(codexDir, "config.toml")
			testhost.Symlink(GinkgoT(), fileA, configLink)

			specWithShared := Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "shared",
						Transport: MCPTransportStdio,
						Command:   "managed-a",
					}},
				}},
			}
			_, err := runPlugin(env, "apply", specWithShared)
			Expect(err).NotTo(HaveOccurred())
			dataA, err := os.ReadFile(fileA)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(dataA)).To(ContainSubstring("[mcp_servers.shared]"))

			// Retarget symlink to fileB which holds an unmanaged server with the same name.
			Expect(os.Remove(configLink)).To(Succeed())
			testhost.Symlink(GinkgoT(), fileB, configLink)

			// Applying the same-name managed spec must report an unmanaged conflict.
			_, err = runPlugin(env, "apply", specWithShared)
			Expect(err).To(MatchError(ContainSubstring("not managed by DevEx")))

			// Applying an empty MCP spec must not delete fileB's unmanaged server.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			dataB, err := os.ReadFile(fileB)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(dataB)).To(ContainSubstring("[mcp_servers.shared]"))
			Expect(string(dataB)).To(ContainSubstring(`command = "unmanaged-b"`))
		})

		It("retains MCP ownership for CODEX_HOME A after applying under CODEX_HOME B with no MCP servers", func() {
			dirA := filepath.Join(home, "codex-home-a")
			dirB := filepath.Join(home, "codex-home-b")
			Expect(os.MkdirAll(dirA, 0o700)).To(Succeed())
			Expect(os.MkdirAll(dirB, 0o700)).To(Succeed())

			envA := newTestEnv(home, map[string]string{"CODEX_HOME": dirA}, "codex")
			envB := newTestEnv(home, map[string]string{"CODEX_HOME": dirB}, "codex")

			// 1. Apply managed server under CODEX_HOME A.
			_, err := runPlugin(envA, "apply", Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "github",
						Transport: MCPTransportHTTP,
						URL:       "https://api.githubcopilot.com/mcp/",
					}},
				}},
			})
			Expect(err).NotTo(HaveOccurred())
			configA := filepath.Join(dirA, "config.toml")
			dataA1, err := os.ReadFile(configA)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(dataA1)).To(ContainSubstring("[mcp_servers.github]"))

			// 2. Apply under CODEX_HOME B with no MCP servers.
			_, err = runPlugin(envB, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())

			// 3. Switch back to CODEX_HOME A with the server removed from config: A's server must be removed.
			_, err = runPlugin(envA, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			dataA2, err := os.ReadFile(configA)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(dataA2)).NotTo(ContainSubstring("[mcp_servers.github]"))
		})

		It("does not mistake a legacy OpenCode server literally named servers for the v2 container in merge or conflict checks", func() {
			env := newTestEnv(home, nil, "opencode")
			openCodeDir := filepath.Join(home, ".config", "opencode")
			Expect(os.MkdirAll(openCodeDir, 0o700)).To(Succeed())
			jsonPath := filepath.Join(openCodeDir, "opencode.json")

			Expect(os.WriteFile(jsonPath, []byte(`{
  "mcp": {
    "servers": {
      "type": "local",
      "command": ["x"],
      "enabled": true
    }
  }
}
`), 0o600)).To(Succeed())

			// Adding "github" must merge at legacy mcp.github (with enabled:true) and keep mcp.servers intact.
			_, err := runPlugin(env, "apply", Spec{
				Agents: []AgentSpec{{
					Name: AgentOpenCode,
					MCPServers: []MCPServerSpec{{
						Name:      "github",
						Transport: MCPTransportHTTP,
						URL:       "https://api.githubcopilot.com/mcp/",
					}},
				}},
			})
			Expect(err).NotTo(HaveOccurred())

			raw, err := os.ReadFile(jsonPath)
			Expect(err).NotTo(HaveOccurred())
			var parsed map[string]any
			Expect(json.Unmarshal(raw, &parsed)).To(Succeed())
			mcpObj := parsed["mcp"].(map[string]any)
			Expect(mcpObj).To(HaveKey("github"))
			ghObj := mcpObj["github"].(map[string]any)
			Expect(ghObj).To(HaveKeyWithValue("enabled", true))
			Expect(ghObj).NotTo(HaveKey("disabled"))
			legacyServersObj := mcpObj["servers"].(map[string]any)
			Expect(legacyServersObj).To(HaveKeyWithValue("type", "local"))
			Expect(legacyServersObj).NotTo(HaveKey("github"))

			// Conflict detection in non-target opencode.json must flag a desired server named "servers".
			jsoncPath := filepath.Join(openCodeDir, "opencode.jsonc")
			Expect(os.WriteFile(jsoncPath, []byte("{\n  \"model\": \"anthropic/claude\"\n}\n"), 0o600)).To(Succeed())
			_, err = runPlugin(env, "apply", Spec{
				Agents: []AgentSpec{{
					Name: AgentOpenCode,
					MCPServers: []MCPServerSpec{{
						Name:      "servers",
						Transport: MCPTransportStdio,
						Command:   "other",
					}},
				}},
			})
			Expect(err).To(MatchError(And(
				ContainSubstring("servers"),
				ContainSubstring("opencode.json"),
			)))
		})

		It("keeps a v2 OpenCode container stable when a managed server has a field-like name such as url", func() {
			env := newTestEnv(home, nil, "opencode")
			openCodeDir := filepath.Join(home, ".config", "opencode")
			Expect(os.MkdirAll(openCodeDir, 0o700)).To(Succeed())
			jsonPath := filepath.Join(openCodeDir, "opencode.json")
			Expect(os.WriteFile(jsonPath, []byte("{\n  \"mcp\": {\n    \"servers\": {}\n  }\n}\n"), 0o600)).To(Succeed())
			spec := Spec{Agents: []AgentSpec{{
				Name:       AgentOpenCode,
				MCPServers: []MCPServerSpec{{Name: "url", Transport: MCPTransportStdio, Command: "url-server"}},
			}}}
			readMCP := func() map[string]any {
				raw, err := os.ReadFile(jsonPath)
				Expect(err).NotTo(HaveOccurred())
				var parsed map[string]any
				Expect(json.Unmarshal(raw, &parsed)).To(Succeed())
				return parsed["mcp"].(map[string]any)
			}
			for range 2 {
				_, err := runPlugin(env, "apply", spec)
				Expect(err).NotTo(HaveOccurred())
				mcpObj := readMCP()
				Expect(mcpObj).NotTo(HaveKey("url"))
				Expect(mcpObj["servers"]).To(HaveKey("url"))
			}
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})
			Expect(err).NotTo(HaveOccurred())
			raw, err := os.ReadFile(jsonPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(raw)).NotTo(ContainSubstring(`"url"`))
		})

		It("warns about a Claude env reference whose default is a literal secret", func() {
			env, _ := newFakeClaudeEnv(home, nil, "claude")
			secret := "ghp_defaultFallbackSecret123456"
			Expect(os.WriteFile(filepath.Join(home, ".claude.json"), []byte(fmt.Sprintf(`{
  "mcpServers": {
    "fallback": {"type": "stdio", "command": "mcp", "args": [], "env": {"GITHUB_TOKEN": "${GITHUB_TOKEN:-%s}"}},
    "plain": {"type": "stdio", "command": "mcp", "args": [], "env": {"GITHUB_TOKEN": "${GITHUB_TOKEN}"}}
  }
}
`, secret)), 0o600)).To(Succeed())
			out, err := runPlugin(env, "diff", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring(`warning: claude MCP server "fallback" field env.GITHUB_TOKEN`))
			Expect(out).NotTo(ContainSubstring(`MCP server "plain"`))
			Expect(out).NotTo(ContainSubstring(secret))

			// A changed preview redacts a literal Authorization fallback and keeps plain references visible.
			Expect(os.WriteFile(filepath.Join(home, ".claude.json"), []byte(fmt.Sprintf(`{
  "mcpServers": {
    "plain": {"type": "http", "url": "https://plain.example.com/mcp", "headers": {"Authorization": "Bearer ${PLAIN_TOKEN}"}},
    "fallback": {"type": "http", "url": "https://fallback.example.com/mcp", "headers": {"Authorization": "Bearer ${API_TOKEN:-%s}"}}
  }
}
`, secret)), 0o600)).To(Succeed())
			out, err = runPlugin(env, "diff", Spec{Agents: []AgentSpec{{
				Name: AgentClaude,
				MCPServers: []MCPServerSpec{{
					Name:      "added",
					Transport: MCPTransportHTTP,
					URL:       "https://added.example.com/mcp",
					Headers:   map[string]string{"Authorization": "Bearer ${env:ADDED_TOKEN}"},
				}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring(`"added"`))
			Expect(out).To(ContainSubstring("Bearer ${ADDED_TOKEN}"))
			Expect(out).To(ContainSubstring(`"Authorization": "***"`))
			Expect(out).NotTo(ContainSubstring(secret))
		})

		It("rejects an http URL whose query string cannot be parsed", func() {
			_, err := ParseSpec(mustMarshalSpec(Spec{
				Agents: []AgentSpec{{
					Name: AgentCodex,
					MCPServers: []MCPServerSpec{{
						Name:      "remote",
						Transport: MCPTransportHTTP,
						URL:       "https://mcp.example.com/mcp?access_token=%zzabc",
					}},
				}},
			}))
			Expect(err).To(MatchError(ContainSubstring("query string is malformed")))
		})

		It("applies non-MCP settings when an agent's MCP section is invalid and DevEx has no MCP work there", func() {
			env, calls := newFakeClaudeEnv(home, nil, "claude", "gemini")
			Expect(os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers": []}`), 0o600)).To(Succeed())
			Expect(os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), []byte(`{"mcpServers": 1}`), 0o600)).To(Succeed())
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{
				{Name: AgentClaude, Model: "claude-sonnet-5-5"},
				{Name: AgentGemini, Model: "gemini-2.5-pro"},
			}})
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(BeEmpty())
			claudeSettings, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(claudeSettings)).To(ContainSubstring(`"model": "claude-sonnet-5-5"`))
			geminiSettings, err := os.ReadFile(filepath.Join(home, ".gemini", "settings.json"))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(geminiSettings)).To(ContainSubstring(`"mcpServers": 1`))
		})

		It("still removes a Claude MCP server when state save fails after claude mcp add-json succeeds", func() {
			env, _ := newFakeClaudeEnv(home, nil, "claude")
			saveCalls := 0
			saveManagedState = func(path string, state ManagedState) error {
				saveCalls++
				if saveCalls == 2 {
					return fmt.Errorf("injected post-add save failure")
				}
				return SaveManagedState(path, state)
			}
			DeferCleanup(func() { saveManagedState = SaveManagedState })

			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentClaude,
				MCPServers: []MCPServerSpec{{Name: "ghost", Transport: MCPTransportStdio, Command: "ghost-mcp"}},
			}}})
			Expect(err).To(HaveOccurred())

			saveManagedState = SaveManagedState
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(filepath.Join(home, ".claude.json"))).NotTo(ContainSubstring("ghost"))
		})

		It("handles unclear Claude MCP servers after a failed command: runs no commands, adopts identical, rejects conflicts, and recovers on retry", func() {
			env, calls := newFakeClaudeEnv(home, nil, "claude")
			claudeJSON := filepath.Join(home, ".claude.json")

			// First add "keep-certain" cleanly.
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentClaude,
				MCPServers: []MCPServerSpec{{Name: "keep-certain", Transport: MCPTransportStdio, Command: "certain-mcp"}},
			}}})
			Expect(err).NotTo(HaveOccurred())

			// Fail adding "ambig" after pending save; pending must NOT be restored.
			origRun := env.RunCommand
			env.RunCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if len(args) >= 5 && args[1] == "add-json" && args[4] == "ambig" {
					return []byte("boom"), fmt.Errorf("exit status 1")
				}
				return origRun(ctx, name, args...)
			}
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name: AgentClaude,
				MCPServers: []MCPServerSpec{
					{Name: "keep-certain", Transport: MCPTransportStdio, Command: "certain-mcp"},
					{Name: "ambig", Transport: MCPTransportStdio, Command: "devex-ambig"},
				},
			}}})
			Expect(err).To(HaveOccurred())
			env.RunCommand = origRun

			// User adds their own "ambig" with a different command.
			Expect(os.WriteFile(claudeJSON, []byte(`{
  "mcpServers": {
    "keep-certain": {"type": "stdio", "command": "certain-mcp", "args": []},
    "ambig": {"type": "stdio", "command": "user-ambig", "args": []}
  }
}
`), 0o600)).To(Succeed())

			// Unclear + desired + different -> conflict error.
			*calls = nil
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentClaude,
				MCPServers: []MCPServerSpec{{Name: "ambig", Transport: MCPTransportStdio, Command: "devex-ambig"}},
			}}})
			Expect(err).To(MatchError(ContainSubstring("not managed by DevEx")))
			Expect(*calls).To(BeEmpty())

			// Unclear + not desired -> run NONE of Claude's MCP commands (not even removing keep-certain), drop ambig, fail.
			*calls = nil
			out, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).To(HaveOccurred())
			Expect(*calls).To(BeEmpty())
			Expect(out).To(And(ContainSubstring("ambig"), ContainSubstring("could not tell")))
			Expect(os.ReadFile(claudeJSON)).To(And(ContainSubstring("user-ambig"), ContainSubstring("certain-mcp")))

			// Next apply removes keep-certain and keeps user's ambig.
			*calls = nil
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(HaveLen(1))
			Expect((*calls)[0].Args).To(Equal([]string{"mcp", "remove", "--scope", "user", "keep-certain"}))
			Expect(os.ReadFile(claudeJSON)).To(And(ContainSubstring("user-ambig"), Not(ContainSubstring("certain-mcp"))))
		})

		It("runs no claude mcp command when .claude.json defines servers twice", func() {
			env, calls := newFakeClaudeEnv(home, nil, "claude")
			claudeJSON := filepath.Join(home, ".claude.json")
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentClaude,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			for _, twice := range []string{
				`{"mcpServers":{"docs":{"command":"mine"},"docs":{"type":"stdio","command":"d","args":[]}}}`,
				`{"mcpServers":{"docs":{"type":"stdio","command":"d","args":[]}},"mcpServers":{}}`,
				`{"mcpServers":{"docs":{"type":"stdio","command":"d","args":[]}},"mcpServers":null}`,
			} {
				Expect(os.WriteFile(claudeJSON, []byte(twice), 0o600)).To(Succeed())
				*calls = nil
				_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
				Expect(err).To(MatchError(And(ContainSubstring("duplicate JSON key"), ContainSubstring("mcpServers"))))
				Expect(*calls).To(BeEmpty())
				Expect(os.ReadFile(claudeJSON)).To(BeEquivalentTo(twice))
			}
		})

		It("keeps the record of an interrupted claude mcp add while a second mcpServers key hides the server", func() {
			env, calls := newFakeClaudeEnv(home, nil, "claude")
			claudeJSON := filepath.Join(home, ".claude.json")
			saveCalls := 0
			saveManagedState = func(path string, state ManagedState) error {
				if saveCalls++; saveCalls == 2 {
					return fmt.Errorf("injected post-add save failure")
				}
				return SaveManagedState(path, state)
			}
			DeferCleanup(func() { saveManagedState = SaveManagedState })
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentClaude,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).To(HaveOccurred())
			saveManagedState = SaveManagedState
			written, err := os.ReadFile(claudeJSON)
			Expect(err).NotTo(HaveOccurred())

			Expect(os.WriteFile(claudeJSON, []byte(`{"mcpServers":{"docs":{"type":"stdio","command":"d","args":[]}},"mcpServers":{}}`), 0o600)).To(Succeed())
			*calls = nil
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).To(MatchError(ContainSubstring("duplicate JSON key")))
			Expect(*calls).To(BeEmpty())

			Expect(os.WriteFile(claudeJSON, written, 0o600)).To(Succeed())
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentClaude}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(claudeJSON)).NotTo(ContainSubstring("docs"))
		})

		It("adopts an identical unclear Claude MCP server when still desired", func() {
			env, calls := newFakeClaudeEnv(home, nil, "claude")
			claudeJSON := filepath.Join(home, ".claude.json")
			origRun := env.RunCommand
			env.RunCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				return []byte("boom"), fmt.Errorf("exit status 1")
			}
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentClaude,
				MCPServers: []MCPServerSpec{{Name: "ambig", Transport: MCPTransportStdio, Command: "devex-ambig"}},
			}}})
			Expect(err).To(HaveOccurred())
			env.RunCommand = origRun

			// User defines ambig with a different command, then spec matches the user's command.
			Expect(os.WriteFile(claudeJSON, []byte(`{"mcpServers":{"ambig":{"type":"stdio","command":"user-ambig","args":[]}}}`), 0o600)).To(Succeed())
			*calls = nil
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentClaude,
				MCPServers: []MCPServerSpec{{Name: "ambig", Transport: MCPTransportStdio, Command: "user-ambig"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(*calls).To(BeEmpty())
		})

		It("edits Codex config.toml containing top-level and nested NaN values including arrays of tables", func() {
			env := newTestEnv(home, nil, "codex")
			configPath := filepath.Join(home, ".codex", "config.toml")
			Expect(os.MkdirAll(filepath.Dir(configPath), 0o700)).To(Succeed())
			Expect(os.WriteFile(configPath, []byte("value = nan\n\n[[metrics]]\nscore = nan\n\n[mcp_servers.other]\ncommand = \"other\"\nthreshold = nan\n"), 0o600)).To(Succeed())

			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentCodex,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(configPath)).To(And(ContainSubstring("[mcp_servers.docs]"), ContainSubstring("value = nan"), ContainSubstring("score = nan")))
		})

		It("removes and replaces Codex managed servers that have nested [[mcp_servers.<name>.x]] array tables with or without a parent header", func() {
			env := newTestEnv(home, nil, "codex")
			configPath := filepath.Join(home, ".codex", "config.toml")

			// With parent [mcp_servers.docs] header.
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentCodex,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			cur, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(configPath, append(cur, []byte("\n[[mcp_servers.docs.x]]\na = 1\n")...), 0o600)).To(Succeed())
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(configPath)).NotTo(ContainSubstring("mcp_servers.docs"))

			// Without parent [mcp_servers.docs] header: replace and then remove.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentCodex,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(configPath, []byte("[[mcp_servers.docs.x]]\na = 1\n"), 0o600)).To(Succeed())
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentCodex,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d2"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			got, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(got)).To(And(ContainSubstring(`command = "d2"`), Not(ContainSubstring("[[mcp_servers.docs.x]]"))))

			Expect(os.WriteFile(configPath, []byte("[[mcp_servers.docs.x]]\na = 1\n"), 0o600)).To(Succeed())
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(configPath)).NotTo(ContainSubstring("mcp_servers.docs"))
		})

		It("preserves trailing user comments at EOF when the last managed Codex server is removed or replaced", func() {
			env := newTestEnv(home, nil, "codex")
			configPath := filepath.Join(home, ".codex", "config.toml")
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentCodex,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).NotTo(HaveOccurred())

			cur, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(configPath, append(cur, []byte("\n# keep this trailing note\n")...), 0o600)).To(Succeed())

			// Replace keeps the EOF comment.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentCodex,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d2"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			got, err := os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(got)).To(And(ContainSubstring(`command = "d2"`), ContainSubstring("# keep this trailing note")))

			// Remove keeps the EOF comment.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentCodex}}})
			Expect(err).NotTo(HaveOccurred())
			got, err = os.ReadFile(configPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(got)).To(And(Not(ContainSubstring("[mcp_servers.docs]")), ContainSubstring("# keep this trailing note")))
		})

		It("accepts an identical unmanaged MCP server in the non-target OpenCode config without copying or owning it", func() {
			env := newTestEnv(home, nil, "opencode")
			ocDir := filepath.Join(home, ".config", "opencode")
			Expect(os.MkdirAll(ocDir, 0o700)).To(Succeed())
			jsonPath := filepath.Join(ocDir, "opencode.json")
			jsoncPath := filepath.Join(ocDir, "opencode.jsonc")

			// Legacy shape in opencode.json.
			legacy := `{"mcp":{"docs":{"type":"local","command":["d"],"enabled":true}}}`
			Expect(os.WriteFile(jsonPath, []byte(legacy), 0o600)).To(Succeed())
			Expect(os.WriteFile(jsoncPath, []byte("{\n  // c\n}\n"), 0o600)).To(Succeed())

			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentOpenCode,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo("{\n  // c\n}\n"))
			Expect(os.ReadFile(jsonPath)).To(BeEquivalentTo(legacy))

			// Withdrawal leaves it where the user put it.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{Name: AgentOpenCode}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(jsonPath)).To(BeEquivalentTo(legacy))

			// V2 shape in opencode.json.
			v2 := `{"mcp":{"servers":{"docs":{"type":"local","command":["d"],"disabled":false}}}}`
			Expect(os.WriteFile(jsonPath, []byte(v2), 0o600)).To(Succeed())
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentOpenCode,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(jsoncPath)).To(BeEquivalentTo("{\n  // c\n}\n"))
		})

		It("only removes empty MCP containers that DevEx created for OpenCode and Gemini", func() {
			// OpenCode user-created v2 mcp.servers container survives withdrawal.
			envOC := newTestEnv(home, nil, "opencode")
			ocPath := filepath.Join(home, ".config", "opencode", "opencode.json")
			Expect(os.MkdirAll(filepath.Dir(ocPath), 0o700)).To(Succeed())
			Expect(os.WriteFile(ocPath, []byte(`{"mcp":{"servers":{}}}`), 0o600)).To(Succeed())
			for _, s := range [][]MCPServerSpec{{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}}, nil} {
				_, err := runPlugin(envOC, "apply", Spec{Agents: []AgentSpec{{Name: AgentOpenCode, MCPServers: s}}})
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(os.ReadFile(ocPath)).To(ContainSubstring(`"servers"`))

			// Gemini user-created mcpServers container survives withdrawal.
			envGem := newTestEnv(home, nil, "gemini")
			gemPath := filepath.Join(home, ".gemini", "settings.json")
			Expect(os.MkdirAll(filepath.Dir(gemPath), 0o700)).To(Succeed())
			Expect(os.WriteFile(gemPath, []byte(`{"mcpServers":{}}`), 0o600)).To(Succeed())
			for _, s := range [][]MCPServerSpec{{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}}, nil} {
				_, err := runPlugin(envGem, "apply", Spec{Agents: []AgentSpec{{Name: AgentGemini, MCPServers: s}}})
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(os.ReadFile(gemPath)).To(ContainSubstring(`"mcpServers"`))

			// DevEx-created mcpServers IS removed when the last managed server goes.
			Expect(os.WriteFile(gemPath, []byte("{}\n"), 0o600)).To(Succeed())
			for _, s := range [][]MCPServerSpec{{{Name: "docs", Transport: MCPTransportStdio, Command: "d"}}, nil} {
				_, err := runPlugin(envGem, "apply", Spec{Agents: []AgentSpec{{Name: AgentGemini, MCPServers: s}}})
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(os.ReadFile(gemPath)).NotTo(ContainSubstring(`"mcpServers"`))
		})

		It("adopts identical unclear file-based MCP servers and rejects conflicting ones", func() {
			env := newTestEnv(home, nil, "gemini")
			p := filepath.Join(home, ".gemini", "settings.json")
			Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
			Expect(os.WriteFile(p, []byte("{}\n"), 0o600)).To(Succeed())

			applyFilePlan = func(fp FilePlan, beforeRename func(string) error) (string, error) {
				if beforeRename != nil {
					Expect(beforeRename("pending-after-stamp")).To(Succeed())
				}
				panic("crash")
			}
			DeferCleanup(func() { applyFilePlan = ApplyFilePlan })
			func() {
				defer func() { _ = recover() }()
				_, _ = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
					Name:       AgentGemini,
					MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
				}}})
			}()
			applyFilePlan = ApplyFilePlan

			// User wrote a different "docs" server -> conflict error when desired differently.
			Expect(os.WriteFile(p, []byte(`{"mcpServers":{"docs":{"command":"user-docs"}}}`), 0o600)).To(Succeed())
			_, err := runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentGemini,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "devex-docs"}},
			}}})
			Expect(err).To(MatchError(ContainSubstring("not managed by DevEx")))

			// Desired identically -> adopted cleanly without error.
			_, err = runPlugin(env, "apply", Spec{Agents: []AgentSpec{{
				Name:       AgentGemini,
				MCPServers: []MCPServerSpec{{Name: "docs", Transport: MCPTransportStdio, Command: "user-docs"}},
			}}})
			Expect(err).NotTo(HaveOccurred())
		})
	})
})

func mustMarshalSpec(spec Spec) []byte {
	data, err := json.Marshal(spec)
	Expect(err).NotTo(HaveOccurred())
	return data
}
