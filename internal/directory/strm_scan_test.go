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
	"time"

	"javboss/internal/db"
	"javboss/internal/models"
	"javboss/internal/util"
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

func TestScanDirectoryEmptyCodedFolders(t *testing.T) {
	shotServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		img := image.NewRGBA(image.Rect(0, 0, 320, 180))
		rng := rand.New(rand.NewSource(11))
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
	codes := []string{"EYAN-047", "ABC-123", "DEF-456", "GHI-789", "JKL-111", "KLM-222", "MNO-333"}
	for _, code := range codes {
		writeTestJPEG(t, filepath.Join(coverDir, strings.ToLower(code)+".jpg"), 800, 538)
	}

	// Completely empty -C folder.
	eyanFolder := filepath.Join(root, "EYAN-047 title actor(2015-12-06)-C")
	// Only artwork, no video/.strm.
	abcFolder := filepath.Join(root, "ABC-123")
	// Coded folders under a plain category folder.
	defFolder := filepath.Join(root, "category", "DEF-456")
	ghiFolder := filepath.Join(root, "category", "GHI-789")
	// Coded series folder containing differently coded empty folders:
	// the series folder itself must not become an entry.
	jklFolder := filepath.Join(root, "ABC-999 series", "JKL-111")
	klmFolder := filepath.Join(root, "ABC-999 series", "KLM-222")
	// Same code nested inside itself: only the outermost folder counts.
	mnoFolder := filepath.Join(root, "MNO-333")
	for _, dir := range []string{eyanFolder, abcFolder, defFolder, ghiFolder, jklFolder, klmFolder, filepath.Join(mnoFolder, "MNO-333")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	abcBackdrop := writeTestJPEG(t, filepath.Join(abcFolder, "backdrop.jpg"), 800, 450)
	// Duplicate .strm copy of the empty EYAN-047 -C entry: must merge.
	dupFolder := filepath.Join(root, "backup", "EYAN-047 title actor(2015-12-06)-C")
	if err := os.MkdirAll(dupFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dupFolder, "EYAN-047.strm"), []byte("/nonexistent/eyan.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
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
	for _, code := range codes {
		jav := models.Jav{Code: code, Title: "Title " + code, ReleaseUnix: 1449360000, DurationMin: 120,
			SampleImages: models.NewJavSampleImagesNotFound()}
		if code == "EYAN-047" {
			jav.SampleImages = models.JavSampleImages{
				{DetailURL: shotServer.URL + "/shot1.jpg"},
				{DetailURL: shotServer.URL + "/shot2.jpg"},
			}
		}
		if err := gdb.Create(&jav).Error; err != nil {
			t.Fatal(err)
		}
	}

	if _, err := deps.ScanDirectory(t.Context(), directory); err != nil {
		t.Fatal(err)
	}

	var videos []models.Video
	if err := gdb.Find(&videos).Error; err != nil {
		t.Fatal(err)
	}
	byFingerprint := map[string]models.Video{}
	for _, v := range videos {
		byFingerprint[v.Fingerprint] = v
	}
	for _, want := range []string{"strm:EYAN-047:C", "strm:ABC-123", "strm:DEF-456", "strm:GHI-789", "strm:JKL-111", "strm:KLM-222", "strm:MNO-333"} {
		if _, ok := byFingerprint[want]; !ok {
			t.Fatalf("missing empty-folder video %s in %+v", want, byFingerprint)
		}
	}
	if _, ok := byFingerprint["strm:ABC-999"]; ok {
		t.Fatal("coded series/category folder became an entry")
	}

	locationsOf := func(videoID int64) []models.VideoLocation {
		t.Helper()
		var locs []models.VideoLocation
		if err := gdb.Where("video_id = ?", videoID).Order("id").Find(&locs).Error; err != nil {
			t.Fatal(err)
		}
		return locs
	}

	// EYAN merged: one empty-folder location + one .strm location, same video.
	eyanVideo := byFingerprint["strm:EYAN-047:C"]
	eyanLocs := locationsOf(eyanVideo.ID)
	if len(eyanLocs) != 2 {
		t.Fatalf("eyan locations = %d, want empty + strm merged", len(eyanLocs))
	}
	emptyCount := 0
	for _, loc := range eyanLocs {
		if loc.IsEmptyFolder {
			emptyCount++
		}
		if loc.JavID == nil {
			t.Fatalf("eyan location not linked: %+v", loc)
		}
	}
	if emptyCount != 1 {
		t.Fatalf("eyan empty locations = %d, want 1", emptyCount)
	}
	// Write-back into the completely empty folder.
	for _, name := range []string{"backdrop.jpg", "poster.jpg", "EYAN-047-shot-1.jpg", "EYAN-047-shot-2.jpg"} {
		if !validSidecarImage(filepath.Join(eyanFolder, name)) {
			t.Fatalf("empty folder writeback %s missing/invalid", name)
		}
	}
	if nfo, err := os.ReadFile(filepath.Join(eyanFolder, "EYAN-047.nfo")); err != nil || !strings.Contains(string(nfo), "Title EYAN-047") {
		t.Fatalf("empty folder nfo missing: %v", err)
	}

	// ABC: existing backdrop kept, poster + nfo filled.
	if got, err := os.ReadFile(filepath.Join(abcFolder, "backdrop.jpg")); err != nil || !bytes.Equal(got, abcBackdrop) {
		t.Fatalf("existing backdrop overwritten: %v", err)
	}
	if !validSidecarImage(filepath.Join(abcFolder, "poster.jpg")) {
		t.Fatal("abc poster not filled")
	}
	if _, err := os.Stat(filepath.Join(abcFolder, "ABC-123.nfo")); err != nil {
		t.Fatalf("abc nfo missing: %v", err)
	}

	// Nested same code: only outermost location.
	mnoLocs := locationsOf(byFingerprint["strm:MNO-333"].ID)
	if len(mnoLocs) != 1 || mnoLocs[0].RelativePath != "MNO-333" || !mnoLocs[0].IsEmptyFolder {
		t.Fatalf("nested same-code locations = %+v", mnoLocs)
	}

	// Derived API fields: empty-only entry is 无文件 state, not STRM/地址失效.
	abcVideo, err := db.Default().GetVideo(t.Context(), byFingerprint["strm:ABC-123"].ID)
	if err != nil || abcVideo == nil {
		t.Fatalf("get abc video: %v", err)
	}
	if !abcVideo.IsEmptyFolder || abcVideo.IsStrm || abcVideo.StrmAvailable != nil {
		t.Fatalf("abc derived fields = empty:%v strm:%v available:%v", abcVideo.IsEmptyFolder, abcVideo.IsStrm, abcVideo.StrmAvailable)
	}

	// Root itself is a coded empty folder: must not become an entry.
	codedRoot := filepath.Join(t.TempDir(), "PQR-444")
	if err := os.MkdirAll(codedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	rootDir := models.Directory{Path: codedRoot, StrmWritebackEnabled: true}
	if err := gdb.Create(&rootDir).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := deps.ScanDirectory(t.Context(), rootDir); err != nil {
		t.Fatal(err)
	}
	var pqrCount int64
	if err := gdb.Model(&models.Video{}).Where("fingerprint = ?", "strm:PQR-444").Count(&pqrCount).Error; err != nil {
		t.Fatal(err)
	}
	if pqrCount != 0 {
		t.Fatal("coded scan root became an empty-folder entry")
	}

	// Adding a .strm into a previously empty folder reuses the same video
	// and replaces the empty location.
	defVideo := byFingerprint["strm:DEF-456"]
	if err := os.WriteFile(filepath.Join(defFolder, "DEF-456.strm"), []byte("/nonexistent/def.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.ScanDirectory(t.Context(), directory); err != nil {
		t.Fatal(err)
	}
	defLocs := locationsOf(defVideo.ID)
	if len(defLocs) != 1 || defLocs[0].IsEmptyFolder || !strings.HasSuffix(defLocs[0].RelativePath, "DEF-456.strm") {
		t.Fatalf("def locations after adding strm = %+v", defLocs)
	}

	// Adding a real video file adopts the placeholder record: same video ID,
	// tags preserved, fingerprint moves to the content fingerprint.
	abcPlaceholder := byFingerprint["strm:ABC-123"]
	tag := models.Tag{Name: "keep-me"}
	if err := gdb.Create(&tag).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Exec("INSERT INTO video_tag(video_id, tag_id) VALUES (?, ?)", abcPlaceholder.ID, tag.ID).Error; err != nil {
		t.Fatal(err)
	}
	state, err := loadDirectorySyncState(t.Context(), directory.ID, newJavLinkBatch(t.Context(), coverDir))
	if err != nil {
		t.Fatal(err)
	}
	defer finishJavLinkBatch(state.javLinks)
	summary := &Summary{}
	realEntry := &FileEntry{
		DirectoryID:   directory.ID,
		DirectoryPath: root,
		RelativePath:  "ABC-123/ABC-123.mp4",
		AbsolutePath:  filepath.Join(abcFolder, "ABC-123.mp4"),
		Filename:      "ABC-123.mp4",
		Size:          12345,
		ModifiedAt:    time.Now().UTC(),
		Fingerprint:   "content-fingerprint-abc",
		DurationSec:   3600,
		Identity:      util.IdentifyStrm("ABC-123", "ABC-123.mp4", ""),
	}
	if err := upsertVideo(t.Context(), realEntry, state, summary); err != nil {
		t.Fatal(err)
	}
	var adopted models.Video
	if err := gdb.First(&adopted, abcPlaceholder.ID).Error; err != nil {
		t.Fatal(err)
	}
	if adopted.Fingerprint != "content-fingerprint-abc" || adopted.Size != 12345 {
		t.Fatalf("adopted video = %+v", adopted)
	}
	var tagCount int64
	if err := gdb.Table("video_tag").Where("video_id = ? AND tag_id = ?", abcPlaceholder.ID, tag.ID).Count(&tagCount).Error; err != nil {
		t.Fatal(err)
	}
	if tagCount != 1 {
		t.Fatal("tags lost during placeholder adoption")
	}
}
