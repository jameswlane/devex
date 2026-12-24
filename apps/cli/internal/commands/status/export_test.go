package status

import "context"

func SetJenkinsHealthURLForTesting(url string) func() {
	prev := jenkinsHealthURL
	jenkinsHealthURL = url
	return func() { jenkinsHealthURL = prev }
}

func SetElasticsearchHealthURLForTesting(url string) func() {
	prev := elasticsearchHealthURL
	elasticsearchHealthURL = url
	return func() { elasticsearchHealthURL = prev }
}

func SetNginxStatusURLForTesting(url string) func() {
	prev := nginxStatusURL
	nginxStatusURL = url
	return func() { nginxStatusURL = prev }
}

func GetNginxMetricsForTesting(ctx context.Context) *PerformanceMetrics {
	return getNginxMetrics(ctx)
}
