package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ReleaseGPU asks the self-hosted Router to stop its idle inference worker.
func (b *LocalBackend) ReleaseGPU(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.BaseURL+"/v1/admin/gpu/release", nil)
	if err != nil {
		return err
	}
	status, raw, err := metadataRequest(b.Client, req)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusNoContent:
		return nil
	case http.StatusConflict:
		return fmt.Errorf("GPU worker is busy (HTTP 409); wait for outstanding tasks to finish")
	case http.StatusNotFound:
		return fmt.Errorf("GPU release is unavailable (HTTP 404); use a local MinerU Router started with --enable-gpu-release")
	default:
		return fmt.Errorf("GPU release failed (HTTP %d): %s", status, strings.TrimSpace(string(raw)))
	}
}

// Detect before submitting: only a missing V1 endpoint selects the legacy API.
// An unhealthy or unauthorized V1 server must never trigger a second submission.
func (b *LocalBackend) detectProtocol(ctx context.Context) error {
	if b.protocolChecked {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.BaseURL+"/v1/health", nil)
	if err != nil {
		return err
	}
	b.authorize(req)
	status, raw, err := metadataRequest(b.Client, req)
	if err != nil {
		return err
	}

	switch status {
	case http.StatusNotFound:
		b.v1 = false
	case http.StatusOK:
		var health struct {
			Status   string `json:"status"`
			Features struct {
				Formats []string `json:"task_output_formats"`
				Sources []string `json:"sources"`
			} `json:"features"`
		}
		if err := json.Unmarshal(raw, &health); err != nil {
			return fmt.Errorf("decode V1 health: %w", err)
		}
		if health.Status != "ok" {
			return fmt.Errorf("unexpected V1 health status: %q", health.Status)
		}
		b.v1 = true
		b.tasks = slices.Contains(health.Features.Formats, "default") && slices.Contains(health.Features.Sources, "upload")
	default:
		return fmt.Errorf("V1 health failed (HTTP %d): %s", status, raw)
	}
	b.protocolChecked = true
	return nil
}

func (b *LocalBackend) v1JSON(ctx context.Context, method, path string, body, result any) error {
	var data io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		data = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.BaseURL+path, data)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	b.authorize(req)
	status, raw, err := metadataRequest(b.Client, req)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("%s %s failed (HTTP %d): %s", method, path, status, raw)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(raw, result)
}

type v1Upload struct {
	ID      string            `json:"id"`
	Status  string            `json:"status"`
	URL     string            `json:"upload_url"`
	Headers map[string]string `json:"upload_headers"`
	File    struct {
		ID string `json:"id"`
	} `json:"file"`
}

func (b *LocalBackend) uploadV1(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	contentType := mime.TypeByExtension(filepath.Ext(path))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	var upload v1Upload
	err = b.v1JSON(ctx, http.MethodPost, "/v1/uploads", map[string]any{
		"filename": filepath.Base(path), "bytes": info.Size(), "mime_type": contentType, "purpose": "parse",
	}, &upload)
	if err != nil {
		return "", err
	}
	if upload.Status != "completed" {
		if upload.ID == "" || upload.URL == "" {
			return "", fmt.Errorf("upload response missing id or upload_url")
		}
		uploadURL, err := b.resolveLink(upload.URL)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, f)
		if err != nil {
			return "", err
		}
		req.ContentLength = info.Size()
		for k, v := range upload.Headers {
			req.Header.Set(k, v)
		}
		b.authorize(req)
		status, raw, err := metadataRequest(b.Client, req)
		if err != nil {
			return "", err
		}
		if status < 200 || status >= 300 {
			return "", fmt.Errorf("upload failed (HTTP %d): %s", status, raw)
		}
		if err := b.v1JSON(ctx, http.MethodPost, "/v1/uploads/"+url.PathEscape(upload.ID)+"/complete", map[string]any{}, &upload); err != nil {
			return "", err
		}
	}
	if upload.File.ID == "" {
		return "", fmt.Errorf("completed upload missing file.id")
	}
	return upload.File.ID, nil
}

func (b *LocalBackend) submitV1(ctx context.Context, paths []string, opts ParseOptions) (string, error) {
	tier, err := localTier(opts.Model)
	if err != nil {
		return "", err
	}
	if tier == "" {
		tier = "standard"
	}
	files := make([]map[string]any, 0, len(paths))
	for _, path := range paths {
		id, err := b.uploadV1(ctx, path)
		if err != nil {
			return "", fmt.Errorf("upload %s: %w", path, err)
		}
		entry := map[string]any{"source": map[string]string{"type": "file_id", "file_id": id}}
		if opts.PageRange != "" {
			entry["page_range"] = opts.PageRange
		}
		files = append(files, entry)
	}
	mode := "auto"
	if opts.OCR {
		mode = "ocr"
	}
	var job struct {
		ID string `json:"job_id"`
	}
	err = b.v1JSON(ctx, http.MethodPost, "/v1/parse/jobs", map[string]any{
		"files": files, "tier": tier, "ocr_mode": mode, "output_formats": []string{"zip"},
	}, &job)
	if err != nil {
		return "", err
	}
	if job.ID == "" {
		return "", fmt.Errorf("submit response missing job_id")
	}
	return job.ID, nil
}

func (b *LocalBackend) statusV1(ctx context.Context, jobID string) (JobStatus, error) {
	var job struct {
		Status string `json:"status"`
		Files  []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
			Output struct {
				Zip *struct {
					ID string `json:"file_id"`
				} `json:"zip"`
			} `json:"output_files"`
		} `json:"files"`
	}
	if err := b.v1JSON(ctx, http.MethodGet, "/v1/parse/jobs/"+url.PathEscape(jobID), nil, &job); err != nil {
		return JobStatus{}, err
	}
	result := JobStatus{JobID: jobID}
	for _, file := range job.Files {
		item := FileResult{Name: file.Name, State: StateRunning}
		switch file.Status {
		case "completed":
			item.State = StateDone
		case "failed", "canceled":
			item.State = StateFailed
		}
		if file.Error != nil {
			item.Error = file.Error.Message
		}
		if file.Output.Zip != nil {
			item.ArtifactID = file.Output.Zip.ID
		}
		if job.Status == "canceled" && item.State == StateRunning {
			item.State = StateFailed
			item.Error = "job canceled"
		}
		result.Files = append(result.Files, item)
	}
	if len(result.Files) == 0 {
		return JobStatus{}, fmt.Errorf("job %s returned no files", jobID)
	}
	result.State = result.Overall()
	return result, nil
}

func (b *LocalBackend) downloadV1(ctx context.Context, status JobStatus, outDir string, verbose bool) ([]string, error) {
	if !status.Terminal() {
		return nil, fmt.Errorf("job %s is not finished yet", status.JobID)
	}
	var written []string
	used := map[string]bool{}
	for _, file := range status.Files {
		if file.State != StateDone {
			continue
		}
		if file.ArtifactID == "" && file.ZipURL == "" {
			return written, fmt.Errorf("missing ZIP output for %s", file.Name)
		}
		dest := outDir
		if len(status.Files) > 1 {
			dest = resultDirectory(outDir, file.Name, used)
		}
		resultURL := file.ZipURL
		if resultURL == "" {
			resultURL = b.BaseURL + "/v1/files/" + url.PathEscape(file.ArtifactID) + "/content"
		}
		paths, err := b.downloadV1Zip(ctx, resultURL, dest, verbose)
		written = append(written, paths...)
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

func (b *LocalBackend) downloadV1Zip(ctx context.Context, resultURL, dest string, verbose bool) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, resultURL, nil)
	if err != nil {
		return nil, err
	}
	b.authorize(req)
	resp, err := b.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed (HTTP %d)", resp.StatusCode)
	}
	tmp, err := os.CreateTemp("", "mineru-cli-*.zip")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, copyErr := io.Copy(tmp, resp.Body)
	closeErr := tmp.Close()
	if copyErr != nil {
		return nil, copyErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return extractZip(tmp.Name(), dest, func(name string) string {
		// V1 bundles already use a flat layout; keep image sidecars with Markdown.
		if !verbose && strings.ToLower(filepath.Ext(name)) == ".json" {
			return ""
		}
		return name
	})
}
