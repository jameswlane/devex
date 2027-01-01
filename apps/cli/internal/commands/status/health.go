package status

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// RunHealthCheck performs application-specific health checks
func RunHealthCheck(ctx context.Context, app *types.AppConfig) string {
	if InContainer(app) {
		return checkContainerHealth(ctx, app)
	}
	switch strings.ToLower(app.Name) {
	case "docker":
		return checkDockerHealth(ctx)
	case "git":
		return checkGitHealth(ctx)
	case "node", "nodejs":
		return checkNodeHealth(ctx)
	case "mysql":
		return checkMySQLHealth(ctx)
	case "postgresql", "postgres":
		return checkPostgreSQLHealth(ctx)
	case "redis":
		return checkRedisHealth(ctx)
	case "nginx":
		return checkNginxHealth(ctx)
	case "apache2", "httpd":
		return checkApacheHealth(ctx)
	case "jenkins":
		return checkJenkinsHealth(ctx)
	case "elasticsearch":
		return checkElasticsearchHealth(ctx)
	case "python", "python3":
		return checkPythonHealth(ctx)
	case "go":
		return checkGoHealth(ctx)
	case "rust":
		return checkRustHealth(ctx)
	case "java":
		return checkJavaHealth(ctx)
	default:
		return "healthy"
	}
}

// unhealthy describes a failed health check with its reason.
func unhealthy(problem string, err error) string {
	return problem + ": " + oneLine(err)
}

// commandHealth runs a command that succeeds on a healthy system.
func commandHealth(ctx context.Context, problem, name string, args ...string) string {
	if _, err := ask(ctx, name, args...); err != nil {
		return unhealthy(problem, err)
	}
	return "healthy"
}

func checkDockerHealth(ctx context.Context) string {
	// Check if Docker daemon is accessible
	return commandHealth(ctx, "Docker daemon not accessible", "docker", "info")
}

func checkGitHealth(ctx context.Context) string {
	identity, err := gitplugin.ReadIdentity(ctx)
	if err != nil {
		return err.Error()
	}
	if !identity.NameSet || strings.TrimSpace(identity.Name) == "" {
		return "Git config not found"
	}
	return "healthy"
}

func checkNodeHealth(ctx context.Context) string {
	// npm doctor can rewrite the npm cache; status only checks that npm runs.
	return commandHealth(ctx, "Node.js environment issues detected", "npm", "--version")
}

func checkMySQLHealth(ctx context.Context) string {
	// Check MySQL connection
	return commandHealth(ctx, "MySQL server not accessible", "mysqladmin", "ping")
}

func checkPostgreSQLHealth(ctx context.Context) string {
	// Check PostgreSQL connection
	return commandHealth(ctx, "PostgreSQL server not ready", "pg_isready")
}

func checkRedisHealth(ctx context.Context) string {
	// Check Redis connection
	output, err := ask(ctx, "redis-cli", "ping")
	if err == nil && !strings.Contains(output, "PONG") { // such as a request for the password
		err = fmt.Errorf("redis-cli ping: %s", output)
	}
	if err != nil {
		return unhealthy("Redis server not responding", err)
	}
	return "healthy"
}

func checkNginxHealth(ctx context.Context) string {
	// Check Nginx configuration
	if !nginxConfigValid(ctx) {
		return "Nginx configuration test failed"
	}
	return "healthy"
}

func checkApacheHealth(ctx context.Context) string {
	// Check Apache configuration
	if !apacheConfigValid(ctx) {
		return "Apache configuration test failed"
	}
	return "healthy"
}

var (
	jenkinsHealthURL       = "http://localhost:8080/login"
	elasticsearchHealthURL = "http://localhost:9200/_cluster/health"
)

func checkJenkinsHealth(ctx context.Context) string {
	// Check Jenkins via HTTP if running
	statusCode, _, err := probeHTTPGet(ctx, jenkinsHealthURL)
	if err == nil && statusCode >= http.StatusBadRequest {
		err = fmt.Errorf("HTTP status %d", statusCode)
	}
	if err != nil {
		return unhealthy("Jenkins web interface not accessible", err)
	}
	return "healthy"
}

func checkElasticsearchHealth(ctx context.Context) string {
	// Check Elasticsearch cluster health
	_, body, err := probeHTTPGet(ctx, elasticsearchHealthURL)
	if err != nil {
		return unhealthy("Elasticsearch cluster not accessible", err)
	}

	if strings.Contains(string(body), `"status":"red"`) {
		return "Elasticsearch cluster status is red"
	}
	return "healthy"
}

func checkPythonHealth(ctx context.Context) string {
	// Check Python installation and pip
	return commandHealth(ctx, "Python pip module not available", "python3", "-c", "import pip; print('OK')")
}

func checkGoHealth(ctx context.Context) string {
	// Check Go environment
	return commandHealth(ctx, "Go environment not properly configured", "go", "env", "GOPATH")
}

func checkRustHealth(ctx context.Context) string {
	// Check Rust toolchain
	return commandHealth(ctx, "Rust compiler not available", "rustc", "--version")
}

func checkJavaHealth(ctx context.Context) string {
	// Check Java runtime
	return commandHealth(ctx, "Java runtime not available", "java", "-version")
}
