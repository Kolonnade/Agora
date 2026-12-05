package api_test

import "github.com/Kolonnade/Agora/internal/store"

// endClaim is a claimed run, as other tests read it. The run-end tests of
// 0060 for teams without the pipeline were replaced by the status-driven
// ones (statusdriven_integration_test.go, 0153, 0154).
type endClaim struct {
	Run struct {
		ID       string         `json:"id"`
		Token    string         `json:"token"`
		Reason   string         `json:"reason"`
		ThreadID *string        `json:"thread_id"`
		TaskID   *string        `json:"task_id"`
		Trigger  *store.Message `json:"trigger"`
		Agent    struct {
			Handle string `json:"handle"`
		} `json:"agent"`
	} `json:"run"`
}
