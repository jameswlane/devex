package main

import (
	_ "embed"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

// NewDockerPlugin creates a new Docker plugin wired for protocol v2.
func NewDockerPlugin() *DockerInstaller {

	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-docker",
		Version:     version,
		Description: "Docker container management and Docker Engine installation",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "docker", "containers", "linux"},
		Provides:    []string{"docker"},
		Requires:    []string{"docker"},
		Schemas:     []string{},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure Docker Engine is running (installs on Fedora, RHEL, Arch, and openSUSE; Debian/Ubuntu install through the apt provider), or ensure containers are running",
				Usage:       "Ensure Docker Engine is installed and running, or ensure containers are running",
				Flags: map[string]string{
					"add-user": "Add current user to docker group",
				},
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install and run Docker containers",
				Usage:       "Install Docker containers or Docker Engine",
				Flags: map[string]string{
					"name":   "Name for the container",
					"port":   "Port mapping (e.g., 8080:80)",
					"env":    "Environment variables",
					"volume": "Volume mounts",
					"detach": "Run container in background",
					"engine": "Install Docker Engine instead of containers",
				},
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Remove Docker containers",
				Usage:       "Remove Docker containers from the system",
				Flags: map[string]string{
					"force":        "Force removal of running containers",
					"with-volumes": "Remove associated volumes",
				},
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check if Docker or requested containers are installed",
				Usage:       "Reports per-item installed/not_installed status",
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Pull latest versions of Docker images",
				Usage:       "Pull updated images from registry",
			},
			{
				Name:        sdk.CommandList,
				Description: "List containers",
				Usage:       "List running or all containers",
				Flags: map[string]string{
					"all": "Show all containers (including stopped)",
				},
			},
			{
				Name:        "remove-engine",
				Description: "Remove the Docker Engine packages ensure-installed installs",
				Usage:       "Remove Docker Engine, keeping images, containers and volumes",
			},
			{
				Name:        "start",
				Description: "Start stopped containers",
				Usage:       "Start one or more stopped containers",
			},
			{
				Name:        "stop",
				Description: "Stop running containers",
				Usage:       "Stop one or more running containers",
			},
			{
				Name:        "restart",
				Description: "Restart containers",
				Usage:       "Restart one or more containers",
			},
			{
				Name:        "logs",
				Description: "Show container logs",
				Usage:       "Display logs from a container",
				Flags: map[string]string{
					"follow": "Follow log output",
					"tail":   "Number of lines to show from the end",
				},
			},
			{
				Name:        "exec",
				Description: "Execute command in container",
				Usage:       "Run a command inside a running container",
				Flags: map[string]string{
					"interactive": "Keep stdin open",
					"tty":         "Allocate a pseudo-TTY",
				},
			},
			{
				Name:        "build",
				Description: "Build Docker image",
				Usage:       "Build Docker image from Dockerfile",
				Flags: map[string]string{
					"tag":      "Name and optionally tag for the image",
					"file":     "Path to Dockerfile",
					"context":  "Build context directory",
					"no-cache": "Don't use cache when building",
				},
			},
			{
				Name:        "pull",
				Description: "Pull Docker image",
				Usage:       "Pull an image from a registry",
			},
			{
				Name:        "push",
				Description: "Push Docker image",
				Usage:       "Push an image to a registry",
			},
			{
				Name:        "images",
				Description: "List Docker images",
				Usage:       "Show locally available images",
			},
			{
				Name:        "rmi",
				Description: "Remove Docker images",
				Usage:       "Remove one or more images",
				Flags: map[string]string{
					"force": "Force removal of images",
				},
			},
			{
				Name:        "status",
				Description: "Check Docker daemon status",
				Usage:       "Check if Docker daemon is running",
			},
			{
				Name:        "compose",
				Description: "Docker Compose operations",
				Usage:       "Manage multi-container applications with Docker Compose",
				Flags: map[string]string{
					"file":    "Compose file path",
					"project": "Project name",
					"detach":  "Run in background",
				},
			},
			{
				Name:        sdk.CommandDescribe,
				Description: "Describe planned actions without mutating system state",
				Usage:       "Return planned actions for ensure-installed",
			},
			{
				Name:        sdk.CommandSchema,
				Description: "Emit JSON Schemas for Docker items and settings",
				Usage:       "Emit item and settings schemas",
			},
		},
	}

	plugin := &DockerInstaller{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "docker"),
		logger:               sdk.NewDefaultLogger(false),
		osReleasePath:        "/etc/os-release",
	}
	plugin.initProvider(info)
	return plugin
}

func main() {
	sdk.Serve(NewDockerPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
