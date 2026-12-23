package sdk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	registry "github.com/viant/agently-core/internal/tool/registry"
	"github.com/viant/agently-core/protocol/mcp/manager"
	"github.com/viant/agently-core/service/auth"
	reportingsvc "github.com/viant/agently-core/service/reporting"
	"github.com/viant/agently-core/service/reporting/catalog"
)

type reportingExecutorStub struct {
	name string
	args map[string]interface{}
	out  interface{}
}

func (s *reportingExecutorStub) ExecuteTool(_ context.Context, name string, args map[string]interface{}) (string, error) {
	s.name = name
	s.args = args
	encoded, err := json.Marshal(s.out)
	return string(encoded), err
}

func TestReportingClientSavedReportLifecycle(t *testing.T) {
	executor := &reportingExecutorStub{out: &reportingsvc.ListReportsResult{
		Reports: []*reportingsvc.ReportSummary{{ReportID: "activity", Title: "Activity"}},
	}}
	client := NewReportingClient(executor)
	listed, err := client.ListReports(context.Background(), &reportingsvc.ListReportsInput{Namespace: "example", Scope: &catalog.ScopeFilter{Key: "collection", Value: json.RawMessage(`"western"`)}})
	require.NoError(t, err)
	require.Equal(t, "reporting:list_reports", executor.name)
	require.Equal(t, "example", executor.args["namespace"])
	require.Equal(t, map[string]any{"key": "collection", "value": "western"}, executor.args["scope"])
	require.Len(t, listed.Reports, 1)

	executor.out = &reportingsvc.DeleteReportResult{ReportID: "activity", Deleted: true}
	deleted, err := client.DeleteReport(context.Background(), &reportingsvc.DeleteReportRequest{ReportID: "activity"})
	require.NoError(t, err)
	require.Equal(t, "reporting:delete_report", executor.name)
	require.True(t, deleted.Deleted)

	executor.out = &reportingsvc.ExportJobStatus{JobID: "job-1", Status: reportingsvc.JobStatusQueued}
	job, err := client.SubmitSavedReportExport(context.Background(), "activity", reportingsvc.ExportFormatPDF)
	require.NoError(t, err)
	require.Equal(t, "reporting:submit_export", executor.name)
	require.Equal(t, "job-1", job.JobID)
	require.Equal(t, "report", executor.args["source"].(map[string]interface{})["kind"])

	executor.out = &reportingsvc.ExportJobStatus{
		JobID:      "job-1",
		Status:     reportingsvc.JobStatusSucceeded,
		ArtifactID: "artifact-1",
	}
	status, err := client.GetExportStatus(context.Background(), "job-1")
	require.NoError(t, err)
	require.Equal(t, "reporting:get_export_status", executor.name)
	require.Equal(t, "job-1", executor.args["jobId"])
	require.Equal(t, reportingsvc.JobStatusSucceeded, status.Status)
	require.Equal(t, "artifact-1", status.ArtifactID)
}

func TestExportHTTPPreservesFillOrderThroughQueue(t *testing.T) {
	// The browser's matching print references the fill in producer key order.
	const fill = `{"version":1,"kind":"reportFill","specVersion":1,"specHash":"sample",` +
		`"source":{"kind":"dashboard.reportBuilder","containerId":"example","stateKey":"example","dataSourceRef":"example"},` +
		`"parameters":{"viewMode":"table","groupBy":"","pageSize":25,"orderField":"","orderDir":"asc"},` +
		`"refinements":[],"calculatedFields":[],"datasets":[],"blocks":[],"diagnostics":[]}`
	const body = `{"reportExportRequest":{"version":1,"kind":"reportExportRequest","target":{"format":"xlsx"},` +
		`"source":{"from":"draft","artifactRef":"report://draft/example"},"reportFill":` + fill + `}}`
	ctx := auth.InjectUser(t.Context(), "test-user")
	mgr, err := manager.New(nil)
	require.NoError(t, err)
	t.Cleanup(func() { mgr.CloseConversation("") })
	reg, err := registry.NewWithManager(mgr)
	require.NoError(t, err)
	store := reportingsvc.NewMemoryStore()
	require.NoError(t, reg.AddInternalService(reportingsvc.New(reportingsvc.Options{Store: store})))
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/tools/reporting:submit_export/execute", strings.NewReader(body))
	req.SetPathValue("name", "reporting:submit_export")
	response := httptest.NewRecorder()
	handleExecuteTool(registryToolHTTPClient{registry: reg})(response, req)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	jobs, err := store.ListJobs(ctx)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, fill, string(jobs[0].ReportFill))
}
