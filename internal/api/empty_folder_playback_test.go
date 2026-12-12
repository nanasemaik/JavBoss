package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"javboss/internal/db"
	"javboss/internal/models"
)

func TestEmptyFolderPlaybackHasNoFile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	root := t.TempDir()
	conn, err := db.Open(filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := conn.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	deps := newTestDependencies()
	deps.database = conn
	deps.bindDatabase(t)

	dir := models.Directory{Path: root}
	video := models.Video{Fingerprint: "strm:ABC-123"}
	for _, row := range []any{&dir, &video} {
		if err := conn.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	folder := filepath.Join(root, "ABC-123")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Default().UpsertEmptyFolderVideoLocation(t.Context(), video.ID, dir.ID, "ABC-123", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	if target, _ := resolvePlayableTargetForVideo(t.Context(), video.ID); target != "" {
		t.Fatalf("empty folder playable target = %q, want none", target)
	}

	body, _ := json.Marshal(map[string]any{
		"video_id": video.ID,
		"path":     "ABC-123",
		"dir_path": root,
	})
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/videos/play", bytes.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	playVideoFile(ctx)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("play empty folder status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "无视频文件") {
		t.Fatalf("play empty folder body = %s, want 无视频文件 message", recorder.Body.String())
	}

	// A merged .strm copy makes the same video playable again.
	backup := filepath.Join(root, "backup", "ABC-123")
	if err := os.MkdirAll(backup, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "ABC-123.strm"), []byte("https://example.com/abc.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Default().UpsertStrmVideoLocation(t.Context(), video.ID, dir.ID, "backup/ABC-123/ABC-123.strm", time.Now().UTC(), "https://example.com/abc.mp4", true); err != nil {
		t.Fatal(err)
	}
	target, subtitleBase := resolvePlayableTargetForVideo(t.Context(), video.ID)
	if target != "https://example.com/abc.mp4" {
		t.Fatalf("merged playable target = %q", target)
	}
	if !strings.HasSuffix(subtitleBase, "ABC-123.strm") {
		t.Fatalf("subtitle base = %q, want strm path", subtitleBase)
	}
}
