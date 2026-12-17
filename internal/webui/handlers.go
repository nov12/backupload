//go:build webui

package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	loc := s.loc(r)
	s.renderError(w, r, http.StatusNotFound, loc.T("error.not_found.heading"), loc.T("error.not_found.message"))
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "overview", s.loc(r).T("overview.title"), "overview", s.overview())
}

func (s *Server) handleTask(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	data, ok := s.taskDetail(name)
	if !ok {
		loc := s.loc(r)
		s.renderError(w, r, http.StatusNotFound, loc.T("error.task_missing.heading"), loc.T("error.task_missing.message", name))
		return
	}
	s.render(w, r, http.StatusOK, "task", name, "overview", data)
}

// jobView is a job as shown by templates.
type jobView struct {
	*job
	Status   string
	Error    string
	Finished time.Time
	Output   string
	Next     int64
}

func viewJob(j *job, withOutput bool) jobView {
	status, errText, finished := j.snapshot()
	view := jobView{job: j, Status: status, Error: errText, Finished: finished}
	if withOutput {
		view.Output, view.Next, _ = j.out.since(0)
	}
	return view
}

func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	var views []jobView
	for _, j := range s.jobs.list() {
		views = append(views, viewJob(j, false))
	}
	s.render(w, r, http.StatusOK, "jobs", s.loc(r).T("jobs.title"), "jobs", views)
}

func (s *Server) jobFromPath(r *http.Request) *job {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		return nil
	}
	return s.jobs.get(id)
}

func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	loc := s.loc(r)
	j := s.jobFromPath(r)
	if j == nil {
		s.renderError(w, r, http.StatusNotFound, loc.T("error.job_missing.heading"), loc.T("error.job_missing.message"))
		return
	}
	s.render(w, r, http.StatusOK, "job", loc.T("job.title", j.ID), "jobs", viewJob(j, true))
}

// handleJobOutput returns new output since ?from=<offset> for live updates.
func (s *Server) handleJobOutput(w http.ResponseWriter, r *http.Request) {
	j := s.jobFromPath(r)
	if j == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	text, next, reset := j.out.since(from)
	status, _, _ := j.snapshot()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"text": text, "next": next, "reset": reset,
		"status": status, "finished": status != jobStatusRun,
	})
}

func (s *Server) handleStartJob(w http.ResponseWriter, r *http.Request) {
	loc := s.loc(r)
	heading := loc.T("error.run.heading")
	snap := s.loadSnapshot()
	if snap.ConfigErr != "" {
		s.renderError(w, r, http.StatusBadRequest, heading, loc.T("error.run.config", snap.ConfigErr))
		return
	}
	taskName := strings.TrimSpace(r.PostFormValue("task"))
	pendingOnly := r.PostFormValue("mode") == "pending"
	if taskName != "" {
		task, ok := snap.task(taskName)
		if !ok {
			s.renderError(w, r, http.StatusBadRequest, heading, loc.T("error.task_missing.message", taskName))
			return
		}
		if !task.Enabled {
			s.renderError(w, r, http.StatusBadRequest, heading, loc.T("error.run.disabled", taskName))
			return
		}
	}

	j, err := s.jobs.start(snap.Config, taskName, pendingOnly, currentSession(r).user)
	if errors.Is(err, errJobRunning) {
		if current := s.jobs.current(); current != nil {
			http.Redirect(w, r, "/jobs/"+strconv.Itoa(current.ID), http.StatusSeeOther)
			return
		}
	}
	if errors.Is(err, errJobsPaused) {
		s.renderError(w, r, http.StatusConflict, heading, loc.T("error.run.paused"))
		return
	}
	if err != nil {
		s.renderError(w, r, http.StatusConflict, heading, err.Error())
		return
	}
	http.Redirect(w, r, "/jobs/"+strconv.Itoa(j.ID), http.StatusSeeOther)
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	j := s.jobFromPath(r)
	if j == nil {
		loc := s.loc(r)
		s.renderError(w, r, http.StatusNotFound, loc.T("error.job_missing.heading"), loc.T("error.job_gone.message"))
		return
	}
	if s.jobs.cancel(j) {
		s.logf("INFO", "web UI: user %q cancelled run #%d", currentSession(r).user, j.ID)
	}
	http.Redirect(w, r, "/jobs/"+strconv.Itoa(j.ID), http.StatusSeeOther)
}

type logsData struct {
	ConfigErr string
	Tail      logTail
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	snap := s.loadSnapshot()
	data := logsData{ConfigErr: snap.ConfigErr}
	if path := strings.TrimSpace(snap.Config.Global.LogFile); path != "" {
		data.Tail = readLogTail(path)
	}
	s.render(w, r, http.StatusOK, "logs", s.loc(r).T("logs.title"), "logs", data)
}

type configData struct {
	Path      string
	ConfigErr string
	Warnings  []string
	Summary   string
	Plan      string
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	snap := s.loadSnapshot()
	data := configData{Path: s.opts.ConfigPath, ConfigErr: snap.ConfigErr}
	if snap.ConfigErr == "" {
		data.Warnings = snap.Config.Warnings
		data.Summary = s.opts.FormatSummary(snap.Config, snap.Tasks)
		data.Plan = s.opts.FormatPlan(snap.Tasks, true)
	}
	s.render(w, r, http.StatusOK, "config", s.loc(r).T("config.title"), "config", data)
}
