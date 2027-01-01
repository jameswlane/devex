package localmodels

const (
	// OllamaUnitPath is the systemd service file written by the Linux Ollama install.
	OllamaUnitPath = "/etc/systemd/system/ollama.service"

	// DefaultOllamaHost is the localhost-only listen address configured for Ollama.
	DefaultOllamaHost = "127.0.0.1:11434"

	// DefaultOllamaBaseURL is the default local HTTP API endpoint for Ollama.
	DefaultOllamaBaseURL = "http://" + DefaultOllamaHost

	// DefaultRegistryBaseURL is the upstream Ollama OCI manifest registry.
	DefaultRegistryBaseURL = "https://registry.ollama.ai"

	// DockerManifestV2MediaType is the Accept header required for Ollama v2 manifests.
	DockerManifestV2MediaType = "application/vnd.docker.distribution.manifest.v2+json"
)
