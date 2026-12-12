package directory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"javboss/internal/common/logging"
	"javboss/internal/db"
	"javboss/internal/jav/scrape"
	"javboss/internal/jav/scrape/cover"
	"javboss/internal/models"
	"javboss/internal/util"
)

// minValidSidecarImageBytes separates real artwork from placeholder files.
// Existing images below this size, undecodable, or with tiny dimensions are
// treated as missing and replaced; valid existing images are never overwritten.
const minValidSidecarImageBytes = 1024
const minValidSidecarImageDimension = 50

// validSidecarImage reports whether an existing image file counts as present.
func validSidecarImage(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < minValidSidecarImageBytes {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	cfg, _, err := image.DecodeConfig(file)
	if err != nil {
		return false
	}
	return cfg.Width >= minValidSidecarImageDimension && cfg.Height >= minValidSidecarImageDimension
}

// strmImageStatus describes which of the three image kinds are present and valid.
type strmImageStatus struct {
	Backdrop bool
	Poster   bool
	Shots    int // number of leading valid shot-N files
}

// inspectStrmImages checks backdrop.jpg, poster.jpg and <code>-shot-N.jpg in folder.
func inspectStrmImages(folder, code string) strmImageStatus {
	status := strmImageStatus{
		Backdrop: validSidecarImage(filepath.Join(folder, "backdrop.jpg")),
		Poster:   validSidecarImage(filepath.Join(folder, "poster.jpg")),
	}
	for n := 1; ; n++ {
		if !validSidecarImage(filepath.Join(folder, fmt.Sprintf("%s-shot-%d.jpg", code, n))) {
			break
		}
		status.Shots = n
	}
	return status
}

// writeStrmSidecars fills missing backdrop/poster/shot images and (re)writes
// the Emby/Jellyfin NFO in the movie folder (the .strm file's folder, or the
// empty coded folder itself). Existing valid images are kept; bad images are
// replaced. freshCoverURL, when set, is the cover from a just-completed
// scrape and is downloaded synchronously if needed.
func writeStrmSidecars(ctx context.Context, coverDir, folder string, jav *models.Jav, freshCoverURL string) error {
	if jav == nil {
		return errors.New("jav metadata is nil")
	}
	code := strings.ToUpper(strings.TrimSpace(jav.Code))
	if code == "" {
		return errors.New("jav code is empty")
	}
	var errs []error

	// NFO is always overwritten with the latest (possibly cached) metadata,
	// even when all images are already complete.
	if err := writeNFOFile(filepath.Join(folder, code+".nfo"), makeJellyfinNFO(jav)); err != nil {
		errs = append(errs, fmt.Errorf("write nfo: %w", err))
	}

	status := inspectStrmImages(folder, code)
	if !status.Backdrop || !status.Poster {
		coverPath, err := ensureCoverFile(ctx, coverDir, code, freshCoverURL)
		if err != nil {
			errs = append(errs, err)
		} else {
			if !status.Backdrop {
				if err := writeBackdropImage(coverPath, filepath.Join(folder, "backdrop.jpg")); err != nil {
					errs = append(errs, fmt.Errorf("write backdrop: %w", err))
				}
			}
			if !status.Poster {
				if err := writePortraitSidecar(coverPath, filepath.Join(folder, "poster.jpg"), jav.CoverCropPosition); err != nil {
					errs = append(errs, fmt.Errorf("write poster: %w", err))
				}
			}
		}
	}

	if err := fillStrmShots(ctx, folder, code, jav); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func ensureCoverFile(ctx context.Context, coverDir, code, freshCoverURL string) (string, error) {
	if coverDir != "" {
		if path, ok := cover.FindPath(coverDir, code); ok {
			return path, nil
		}
		if freshCoverURL != "" {
			if err := cover.DownloadFromURL(ctx, coverDir, code, freshCoverURL); err == nil {
				if path, ok := cover.FindPath(coverDir, code); ok {
					return path, nil
				}
			} else {
				logging.Error("strm writeback cover download failed code=%s err=%v", code, err)
			}
		}
	}
	if path, ok := cover.Ensure(ctx, code); ok {
		return path, nil
	}
	cover.Enqueue(code)
	return "", fmt.Errorf("cover for %s is not available yet", code)
}

// writeBackdropImage stores the full cover as backdrop.jpg, converting to
// JPEG when the cached cover uses another format.
func writeBackdropImage(coverPath, target string) error {
	if strings.EqualFold(filepath.Ext(coverPath), ".jpg") || strings.EqualFold(filepath.Ext(coverPath), ".jpeg") {
		return copyFileAtomically(coverPath, target)
	}
	file, err := os.Open(coverPath)
	if err != nil {
		return err
	}
	defer file.Close()
	img, _, err := image.Decode(file)
	if err != nil {
		return fmt.Errorf("decode cover: %w", err)
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 92}); err != nil {
		return fmt.Errorf("encode backdrop: %w", err)
	}
	return writeFileAtomically(target, &encoded, 0o644)
}

// fillStrmShots downloads every scraped preview image that is missing or bad,
// numbering them <code>-shot-1.jpg, shot-2.jpg, ... in scrape order.
func fillStrmShots(ctx context.Context, folder, code string, jav *models.Jav) error {
	images := jav.SampleImages
	if images.IsNotFound() {
		return nil
	}
	if len(images) == 0 {
		resolved, err := lookupStrmSampleImages(ctx, code)
		if err != nil {
			return fmt.Errorf("lookup sample images: %w", err)
		}
		if len(resolved) == 0 {
			// No previews exist for this title; shots cannot be filled.
			// Mark not-found so later scans do not repeat the lookup.
			if jav.ID > 0 {
				_ = db.Default().MarkJavSampleImagesNotFound(ctx, jav.ID)
			}
			return nil
		}
		images = resolved
		if jav.ID > 0 {
			if stored, err := db.Default().SetJavSampleImagesIfEmpty(ctx, jav.ID, images); err == nil && len(stored) > 0 {
				images = stored
			}
		}
	}

	var errs []error
	for i, sample := range images {
		target := filepath.Join(folder, fmt.Sprintf("%s-shot-%d.jpg", code, i+1))
		if validSidecarImage(target) {
			continue
		}
		if err := downloadShotImage(ctx, sample, target); err != nil {
			errs = append(errs, fmt.Errorf("shot %d: %w", i+1, err))
		}
	}
	return errors.Join(errs...)
}

func lookupStrmSampleImages(ctx context.Context, code string) (models.JavSampleImages, error) {
	// Same provider order as the sample-image API; results are cached in the
	// jav row (or marked not-found) so scans do not repeat the lookup.
	providers := []scrape.Provider{
		scrape.ProviderJavMenu,
		scrape.ProviderJavBus,
	}
	var lookupErrs []error
	for _, provider := range providers {
		providerCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		info, err := scrape.LookupJavByCode(providerCtx, code, provider)
		cancel()
		if err != nil {
			if !errors.Is(err, scrape.ErrNotFound) {
				lookupErrs = append(lookupErrs, fmt.Errorf("%s: %w", provider.String(), err))
			}
			continue
		}
		if info == nil || len(info.SampleImages) == 0 {
			continue
		}
		images := make(models.JavSampleImages, 0, len(info.SampleImages))
		for _, sample := range info.SampleImages {
			images = append(images, models.JavSampleImage{
				ThumbnailURL: strings.TrimSpace(sample.ThumbnailURL),
				DetailURL:    strings.TrimSpace(sample.DetailURL),
			})
		}
		return images, nil
	}
	return nil, errors.Join(lookupErrs...)
}

func downloadShotImage(ctx context.Context, sample models.JavSampleImage, target string) error {
	urls := []string{strings.TrimSpace(sample.DetailURL), strings.TrimSpace(sample.ThumbnailURL)}
	var lastErr error
	for _, rawURL := range urls {
		if rawURL == "" {
			continue
		}
		if err := downloadImageAsJPEG(ctx, rawURL, target); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	if lastErr == nil {
		return errors.New("sample image has no url")
	}
	return lastErr
}

func downloadImageAsJPEG(ctx context.Context, rawURL, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("build image request: %w", err)
	}
	util.SetJavImageRequestHeaders(req)
	resp, err := util.DefaultCachedHTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("download image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download image: status %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("read image: %w", err)
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("decode image: %w", err)
	}
	if img.Bounds().Dx() < minValidSidecarImageDimension || img.Bounds().Dy() < minValidSidecarImageDimension {
		return fmt.Errorf("image too small: %dx%d", img.Bounds().Dx(), img.Bounds().Dy())
	}
	if format == "jpeg" && len(data) >= minValidSidecarImageBytes {
		return writeFileAtomically(target, bytes.NewReader(data), 0o644)
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 92}); err != nil {
		return fmt.Errorf("encode image: %w", err)
	}
	return writeFileAtomically(target, &encoded, 0o644)
}
