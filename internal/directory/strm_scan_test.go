package directory

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javboss/internal/db"
	"javboss/internal/models"
)

// writeTestJPEG writes a noisy JPEG large enough to pass sidecar validation.
func writeTestJPEG(t *testing.T, path string, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	rng := rand.New(rand.NewSource(42))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestScanDirectoryStrmEntriesAndWriteback(t *testing.T) {
	shotServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".mp4") {
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("video"))
			return
		}
		img := image.NewRGBA(image.Rect(0, 0, 320, 180))
		rng := rand.New(rand.NewSource(7))
		for y := 0; y < 180; y++ {
			for x := 0; x < 320; x++ {
				img.Set(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
			}
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
	defer shotServer.Close()

	root := t.TempDir()
	coverDir := t.TempDir()
	writeTestJPEG(t, filepath.Join(coverDir, "eyan-047.jpg"), 800, 538)

	// EYAN-047 -C: relative target, backdrop present, poster missing,
	// shot-1 bad (0 bytes), shot-2 missing.
	eyanFolder := filepath.Join(root, "EYAN-047 title actor(2015-12-06)-C")
	videosDir := filepath.Join(filepath.Dir(root), "strm-target-videos")
	if err := os.MkdirAll(videosDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(videosDir, "eyan.mp4"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(eyanFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(eyanFolder, "EYAN-047.strm"), []byte("../../strm-target-videos/eyan.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	backdropBytes := writeTestJPEG(t, filepath.Join(eyanFolder, "backdrop.jpg"), 800, 450)
	if err := os.WriteFile(filepath.Join(eyanFolder, "EYAN-047-shot-1.jpg"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Duplicate copy of the same code+version with a dead target: merges.
	dupFolder := filepath.Join(root, "backup", "EYAN-047 title actor(2015-12-06)-C")
	if err := os.MkdirAll(dupFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupFolder, "EYAN-047.strm"), []byte("/nonexistent/eyan.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// HTTP target and dead local target, with complete artwork so write-back
	// needs no cover/sample downloads.
	for folder, target := range map[string]string{
		"ABC-123": shotServer.URL + "/movie.mp4",
		"DEF-456": "/nonexistent/def.mp4",
	} {
		dir := filepath.Join(root, folder)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, folder+".strm"), []byte(target+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeTestJPEG(t, filepath.Join(dir, "backdrop.jpg"), 800, 450)
		writeTestJPEG(t, filepath.Join(dir, "poster.jpg"), 376, 538)
		writeTestJPEG(t, filepath.Join(dir, folder+"-shot-1.jpg"), 320, 180)
	}

	deps := newTestDependencies()
	deps.Manager = New(Options{CoverDir: coverDir})
	gdb, err := db.Open(filepath.Join(t.TempDir(), "scan.db"))
	if err != nil {
		t.Fatal(err)
	}
	deps.database = gdb
	deps.bindDatabase(t)
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	directory := models.Directory{Path: root, StrmWritebackEnabled: true}
	if err := gdb.Create(&directory).Error; err != nil {
		t.Fatal(err)
	}
	// Pre-existing JAV metadata so linking needs no network scrape.
	eyan := models.Jav{
		Code:        "EYAN-047",
		Title:       "Test Title",
		ReleaseUnix: 1449360000,
		DurationMin: 120,
		SampleImages: models.JavSampleImages{
			{DetailURL: shotServer.URL + "/shot1.jpg"},
			{DetailURL: shotServer.URL + "/shot2.jpg"},
		},
	}
	idol := models.JavIdol{Name: "Test Actor"}
	for _, row := range []any{&eyan, &idol, &models.Jav{Code: "ABC-123", Title: "A", SampleImages: models.NewJavSampleImagesNotFound()}, &models.Jav{Code: "DEF-456", Title: "D", SampleImages: models.NewJavSampleImagesNotFound()}} {
		if err := gdb.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := gdb.Create(&models.JavIdolMap{JavID: eyan.ID, JavIdolID: idol.ID}).Error; err != nil {
		t.Fatal(err)
	}

	summary, err := deps.ScanDirectory(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	if summary.FilesSeen != 4 {
		t.Fatalf("files seen = %d, want 4 strm entries", summary.FilesSeen)
	}

	var videos []models.Video
	if err := gdb.Find(&videos).Error; err != nil {
		t.Fatal(err)
	}
	byFingerprint := map[string]models.Video{}
	for _, v := range videos {
		byFingerprint[v.Fingerprint] = v
	}
	eyanVideo, ok := byFingerprint["strm:EYAN-047:C"]
	if !ok {
		t.Fatalf("videos = %+v, want strm:EYAN-047:C", byFingerprint)
	}
	var eyanLocations []models.VideoLocation
	if err := gdb.Where("video_id = ?", eyanVideo.ID).Find(&eyanLocations).Error; err != nil {
		t.Fatal(err)
	}
	if len(eyanLocations) != 2 {
		t.Fatalf("duplicate strm locations = %d, want merged video with 2 locations", len(eyanLocations))
	}
	available := 0
	for _, loc := range eyanLocations {
		if loc.JavID == nil || *loc.JavID != eyan.ID {
			t.Fatalf("location not linked to jav: %+v", loc)
		}
		if loc.StrmAvailable {
			available++
		}
	}
	if available != 1 {
		t.Fatalf("available duplicate locations = %d, want 1", available)
	}

	var defLoc models.VideoLocation
	if err := gdb.Where("relative_path LIKE ?", "DEF-456%").First(&defLoc).Error; err != nil {
		t.Fatal(err)
	}
	if defLoc.StrmAvailable {
		t.Fatal("dead local target marked available")
	}
	var abcLoc models.VideoLocation
	if err := gdb.Where("relative_path LIKE ?", "ABC-123%").First(&abcLoc).Error; err != nil {
		t.Fatal(err)
	}
	if !abcLoc.StrmAvailable {
		t.Fatal("http target marked unavailable")
	}

	// Write-back: backdrop untouched, poster created, bad shot-1 replaced,
	// shot-2 filled, NFO written with title and actor.
	gotBackdrop, err := os.ReadFile(filepath.Join(eyanFolder, "backdrop.jpg"))
	if err != nil || !bytes.Equal(gotBackdrop, backdropBytes) {
		t.Fatalf("existing backdrop was overwritten: %v", err)
	}
	for _, name := range []string{"poster.jpg", "EYAN-047-shot-1.jpg", "EYAN-047-shot-2.jpg"} {
		if !validSidecarImage(filepath.Join(eyanFolder, name)) {
			t.Fatalf("writeback image %s missing or invalid", name)
		}
	}
	nfo, err := os.ReadFile(filepath.Join(eyanFolder, "EYAN-047.nfo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(nfo), "Test Title") || !strings.Contains(string(nfo), "Test Actor") {
		t.Fatalf("nfo missing title/actor:\n%s", nfo)
	}
}
