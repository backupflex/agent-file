package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/go-core-fx/fiberfx"
	"github.com/go-core-fx/fiberfx/validation"
	"github.com/go-playground/validator/v10"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"

	"github.com/backupflex/agent-file/pkg/agentcore/agent"
	"github.com/backupflex/agent-file/pkg/agentcore/api"
	"github.com/backupflex/agent-file/pkg/agentcore/source"
)

// fakeService scripts one error per Service method so the errorsHandler
// mapping table can be exercised end-to-end over HTTP without touching
// the real service/store.
type fakeService struct {
	createErr   error
	getTaskErr  error
	updateErr   error
	deleteErr   error
	startRunErr error
	getJobErr   error
	task        agent.Task
	job         agent.JobRecord
}

func (f *fakeService) CreateTask(t agent.Task) (agent.Task, error) {
	if f.createErr != nil {
		return agent.Task{}, f.createErr
	}
	return t, nil
}

func (f *fakeService) GetTask(string) (agent.Task, error) {
	if f.getTaskErr != nil {
		return agent.Task{}, f.getTaskErr
	}
	return f.task, nil
}

func (f *fakeService) ListTasks() []agent.Task { return nil }

func (f *fakeService) UpdateTask(string, agent.Task) (agent.Task, error) {
	if f.updateErr != nil {
		return agent.Task{}, f.updateErr
	}
	return f.task, nil
}

func (f *fakeService) DeleteTask(string) error { return f.deleteErr }

func (f *fakeService) StartRun(agent.Task) (agent.JobRecord, error) {
	if f.startRunErr != nil {
		return agent.JobRecord{}, f.startRunErr
	}
	return f.job, nil
}

func (f *fakeService) GetJob(string) (agent.JobRecord, error) {
	if f.getJobErr != nil {
		return agent.JobRecord{}, f.getJobErr
	}
	return f.job, nil
}

func (f *fakeService) ListJobs() []agent.JobRecord { return nil }

func (f *fakeService) Wait() {}

// newFakeApp mirrors production wiring: app-level JSON error handler
// (unknown errors -> generic 500) + group validation.Middleware +
// handler registration (errorsHandler wraps the task/job groups).
func newFakeApp(svc agent.Service) *fiber.App {
	h := api.NewHandler(svc, validator.New(), zap.NewNop())
	app := fiber.New(fiber.Config{ErrorHandler: fiberfx.NewJSONErrorHandler(zap.NewNop())})
	v1 := app.Group("/api/v1")
	v1.Use(validation.Middleware)
	h.Register(v1)
	return app
}

var errBoom = errors.New("boom db connection refused")

// TestErrorsHandlerMapping asserts the single-source-of-truth mapping:
// every sentinel row renders its byte-identical pre-refactor status and
// message (err.Error() verbatim, details omitted), and unknown errors
// delegate untouched to the app handler (generic 500, no leak).
func TestErrorsHandlerMapping(t *testing.T) {
	t.Parallel()
	taskOK := agent.Task{
		ID:     "demo",
		Source: source.SourceConfig{Type: "file", Config: json.RawMessage(`{"path":"/x"}`)},
	}
	jobOK := agent.JobRecord{ID: "job-1", TaskID: "demo"}
	cases := []struct {
		name       string
		svc        *fakeService
		method     string
		path       string
		body       string
		wantCode   int
		wantBody   string // exact bytes (trimmed); empty = skip exact check
		notContain string
	}{
		{
			name:     "create exists wrapped 409",
			svc:      &fakeService{createErr: fmt.Errorf("%w: %q", agent.ErrTaskExists, "demo")},
			method:   http.MethodPost,
			path:     "/api/v1/tasks",
			body:     `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`,
			wantCode: http.StatusConflict,
			wantBody: `{"message":"task already exists: \"demo\"","code":409}`,
		},
		{
			name:     "create exists bare 409",
			svc:      &fakeService{createErr: agent.ErrTaskExists},
			method:   http.MethodPost,
			path:     "/api/v1/tasks",
			body:     `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`,
			wantCode: http.StatusConflict,
			wantBody: `{"message":"task already exists","code":409}`,
		},
		{
			name:     "create invalid wrapped 400",
			svc:      &fakeService{createErr: fmt.Errorf("%w: %w", agent.ErrInvalidTask, source.ErrUnknownSource)},
			method:   http.MethodPost,
			path:     "/api/v1/tasks",
			body:     `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`,
			wantCode: http.StatusBadRequest,
			wantBody: `{"message":"invalid task: unknown source type","code":400}`,
		},
		{
			name:       "create unknown delegates 500 generic",
			svc:        &fakeService{createErr: errBoom},
			method:     http.MethodPost,
			path:       "/api/v1/tasks",
			body:       `{"id":"demo","source":{"type":"file","config":{"path":"/x"}}}`,
			wantCode:   http.StatusInternalServerError,
			wantBody:   `{"message":"Internal Server Error","code":500}`,
			notContain: "boom",
		},
		{
			name:     "get task not found 404",
			svc:      &fakeService{getTaskErr: fmt.Errorf("%w: %q", agent.ErrTaskNotFound, "nope")},
			method:   http.MethodGet,
			path:     "/api/v1/tasks/nope",
			wantCode: http.StatusNotFound,
			wantBody: `{"message":"task not found: \"nope\"","code":404}`,
		},
		{
			name:       "get task unknown delegates 500 generic",
			svc:        &fakeService{getTaskErr: errBoom},
			method:     http.MethodGet,
			path:       "/api/v1/tasks/demo",
			wantCode:   http.StatusInternalServerError,
			wantBody:   `{"message":"Internal Server Error","code":500}`,
			notContain: "boom",
		},
		{
			name:     "update not found 404",
			svc:      &fakeService{updateErr: fmt.Errorf("%w: %q", agent.ErrTaskNotFound, "nope")},
			method:   http.MethodPut,
			path:     "/api/v1/tasks/nope",
			body:     `{"source":{"type":"file","config":{"path":"/x"}}}`,
			wantCode: http.StatusNotFound,
			wantBody: `{"message":"task not found: \"nope\"","code":404}`,
		},
		{
			name:     "update invalid 400",
			svc:      &fakeService{updateErr: fmt.Errorf("%w: bad schedule", agent.ErrInvalidTask)},
			method:   http.MethodPut,
			path:     "/api/v1/tasks/demo",
			body:     `{"source":{"type":"file","config":{"path":"/x"}}}`,
			wantCode: http.StatusBadRequest,
			wantBody: `{"message":"invalid task: bad schedule","code":400}`,
		},
		{
			name:     "delete not found 404",
			svc:      &fakeService{deleteErr: fmt.Errorf("%w: %q", agent.ErrTaskNotFound, "nope")},
			method:   http.MethodDelete,
			path:     "/api/v1/tasks/nope",
			wantCode: http.StatusNotFound,
			wantBody: `{"message":"task not found: \"nope\"","code":404}`,
		},
		{
			name:     "run task not found 404",
			svc:      &fakeService{getTaskErr: fmt.Errorf("%w: %q", agent.ErrTaskNotFound, "nope")},
			method:   http.MethodPost,
			path:     "/api/v1/tasks/nope/run",
			wantCode: http.StatusNotFound,
			wantBody: `{"message":"task not found: \"nope\"","code":404}`,
		},
		{
			name:     "run job running 409",
			svc:      &fakeService{task: taskOK, startRunErr: fmt.Errorf("%w: %s", agent.ErrJobRunning, "job-9")},
			method:   http.MethodPost,
			path:     "/api/v1/tasks/demo/run",
			wantCode: http.StatusConflict,
			wantBody: `{"message":"job already running for task: job-9","code":409}`,
		},
		{
			name:     "run start not found 404",
			svc:      &fakeService{task: taskOK, startRunErr: fmt.Errorf("%w: %q", agent.ErrTaskNotFound, "demo")},
			method:   http.MethodPost,
			path:     "/api/v1/tasks/demo/run",
			wantCode: http.StatusNotFound,
			wantBody: `{"message":"task not found: \"demo\"","code":404}`,
		},
		{
			name:       "run unknown delegates 500 generic",
			svc:        &fakeService{task: taskOK, startRunErr: errBoom},
			method:     http.MethodPost,
			path:       "/api/v1/tasks/demo/run",
			wantCode:   http.StatusInternalServerError,
			wantBody:   `{"message":"Internal Server Error","code":500}`,
			notContain: "boom",
		},
		{
			name:     "get job not found 404",
			svc:      &fakeService{getJobErr: fmt.Errorf("%w: %q", agent.ErrJobNotFound, "nope")},
			method:   http.MethodGet,
			path:     "/api/v1/jobs/nope",
			wantCode: http.StatusNotFound,
			wantBody: `{"message":"job not found: \"nope\"","code":404}`,
		},
		{
			name:       "get job unknown delegates 500 generic",
			svc:        &fakeService{getJobErr: errBoom},
			method:     http.MethodGet,
			path:       "/api/v1/jobs/job-1",
			wantCode:   http.StatusInternalServerError,
			wantBody:   `{"message":"Internal Server Error","code":500}`,
			notContain: "boom",
		},
		{
			name:     "get task success passes through",
			svc:      &fakeService{task: taskOK},
			method:   http.MethodGet,
			path:     "/api/v1/tasks/demo",
			wantCode: http.StatusOK,
		},
		{
			name:     "run success passes through 202",
			svc:      &fakeService{task: taskOK, job: jobOK},
			method:   http.MethodPost,
			path:     "/api/v1/tasks/demo/run",
			wantCode: http.StatusAccepted,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app := newFakeApp(tc.svc)
			code, body := doReq(t, app, tc.method, tc.path, tc.body)
			if code != tc.wantCode {
				t.Fatalf("code=%d want %d body=%s", code, tc.wantCode, body)
			}
			if tc.wantBody != "" && strings.TrimSpace(string(body)) != tc.wantBody {
				t.Errorf("body=%s want exact %s", body, tc.wantBody)
			}
			if tc.notContain != "" && strings.Contains(string(body), tc.notContain) {
				t.Errorf("body leaks internal error %q: %s", tc.notContain, body)
			}
			if tc.wantCode >= http.StatusBadRequest {
				assertErrorResponse(t, tc.name, body, tc.wantCode)
			}
		})
	}
}

// TestErrorsHandlerValidationSingleRendered: request-body validation
// errors keep rendering through validation.Middleware (400 + details);
// errorsHandler must pass them through untouched (no second renderer).
// Note (C8-source): a config object missing impl fields (path) is no
// longer a body-validation error; it passes core checks and is
// rejected at the Service ConfigValidator hook as a plain 400 with no
// details. That case is covered by TestErrorResponseShapeValidationDetails.
func TestErrorsHandlerValidationSingleRendered(t *testing.T) {
	t.Parallel()
	app := newFakeApp(&fakeService{})
	for _, tc := range []struct{ name, payload string }{
		{"missing source", `{}`},
		{"missing config", `{"id":"a","source":{"type":"file"}}`},
		{"slash id", `{"id":"a/b","source":{"type":"file","config":{"path":"/x"}}}`},
	} {
		code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks", tc.payload)
		if code != http.StatusBadRequest {
			t.Errorf("%s: code=%d want 400 body=%s", tc.name, code, body)
			continue
		}
		assertErrorResponse(t, tc.name, body, http.StatusBadRequest)
		if !strings.Contains(string(body), `"details":[{`) {
			t.Errorf("%s: validation details missing: %s", tc.name, body)
		}
		if !strings.Contains(string(body), `"message":"validation failed:`) {
			t.Errorf("%s: validation message shape changed: %s", tc.name, body)
		}
	}
}

// TestErrorsHandlerWireBytesRealService locks byte-identical wire bodies
// against the real service (store %w detail messages are the wire text).
func TestErrorsHandlerWireBytesRealService(t *testing.T) {
	t.Parallel()
	app := newTestApp(okSource(), &fakeStore{})

	wire := []struct {
		label, method, path, payload, want string
		wantCode                           int
	}{
		{"task 404", http.MethodGet, "/api/v1/tasks/nope", "",
			`{"message":"task not found: \"nope\"","code":404}`, http.StatusNotFound},
		{"job 404", http.MethodGet, "/api/v1/jobs/nope", "",
			`{"message":"job not found: \"nope\"","code":404}`, http.StatusNotFound},
	}
	for _, tc := range wire {
		code, body := doReq(t, app, tc.method, tc.path, tc.payload)
		if code != tc.wantCode || strings.TrimSpace(string(body)) != tc.want {
			t.Errorf("%s wire: code=%d body=%s", tc.label, code, body)
		}
	}
	doReq(t, app, http.MethodPost, "/api/v1/tasks", `{"id":"dup","source":{"type":"file","config":{"path":"/x"}}}`)
	code, body := doReq(t, app, http.MethodPost, "/api/v1/tasks",
		`{"id":"dup","source":{"type":"file","config":{"path":"/x"}}}`)
	wantConf := `{"message":"task already exists: \"dup\"","code":409}`
	if code != http.StatusConflict || strings.TrimSpace(string(body)) != wantConf {
		t.Errorf("dup 409 wire: code=%d body=%s", code, body)
	}
	// Unknown source type: service ErrInvalidTask -> 400, message raw.
	code, body = doReq(
		t,
		app,
		http.MethodPost,
		"/api/v1/tasks",
		`{"id":"u1","source":{"type":"mysql","config":{"path":"/x"}}}`,
	)
	if code != http.StatusBadRequest {
		t.Errorf("unknown type: code=%d want 400 body=%s", code, body)
	}
	assertErrorResponse(t, "unknown type", body, http.StatusBadRequest)
	if strings.Contains(string(body), `"details"`) {
		t.Errorf("service 400 must carry no details: %s", body)
	}
}
