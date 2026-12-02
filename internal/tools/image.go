package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Images: the model sees them as data URLs in the message (OpenAI "image_url" parts).
// PNG, JPEG, GIF and BMP go as they are (llama.cpp's image loader reads those); other formats
// and very big files are converted with ImageMagick or ffmpeg when one of them is installed.

const maxImageBytes = 4 << 20 // bigger files are shrunk first: they are sent with every request

var imageExtRe = `(?:png|jpe?g|gif|bmp|webp|tiff?|avif|heic)`

// a path ending in an image extension: quoted (spaces allowed), or bare with "\ " escapes
// (what terminals paste for a dropped file), or a file:// URL
var imagePathRe = regexp.MustCompile(`(?i)'([^'\n]+\.` + imageExtRe + `)'|"([^"\n]+\.` + imageExtRe + `)"|((?:file://)?(?:[^\s'"` + "`" + `]|\\ )+\.` + imageExtRe + `)\b`)

var imageNameRe = regexp.MustCompile(`(?i)\.` + imageExtRe + `$`)

// IsImagePath: the file name has an image extension
func IsImagePath(p string) bool { return imageNameRe.MatchString(p) }

// FindImages returns the image files named in a message (absolute paths, in order, once each)
// that exist. Relative paths are taken from dir.
func FindImages(text, dir string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range imagePathRe.FindAllStringSubmatch(text, -1) {
		p := m[1] + m[2] + m[3]
		if strings.HasPrefix(p, "file://") {
			if u, err := url.Parse(p); err == nil {
				p = u.Path
			}
		}
		p = strings.ReplaceAll(p, `\ `, " ")
		p = strings.TrimLeft(p, "(<[")
		p = resolve(p, dir)
		if seen[p] {
			continue
		}
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func resolve(p, dir string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

// ImageArg loads the image a view_image call names (path relative to dir).
func ImageArg(dir string, args map[string]any) (string, error) {
	p := strings.TrimSpace(Str(args["path"]))
	if p == "" {
		return "", errors.New("path is empty")
	}
	return LoadImage(resolve(p, dir))
}

// LoadImage reads an image file as a data URL, converting or shrinking it when needed.
func LoadImage(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	mime := sniffImage(b)
	if mime == "" || len(b) > maxImageBytes {
		// unsupported format (WebP, TIFF, AVIF, HEIC, ...) or too big: convert to JPEG, at most 1600 px
		cb, cerr := convertImage(path)
		if cerr != nil {
			if mime == "" {
				return "", fmt.Errorf("%s: not a PNG, JPEG, GIF or BMP image, and converting it failed (%v): install ImageMagick or ffmpeg", filepath.Base(path), cerr)
			}
			if len(b) > 4*maxImageBytes {
				return "", fmt.Errorf("%s: image too big (%d MB)", filepath.Base(path), len(b)>>20)
			}
		} else {
			b, mime = cb, "image/jpeg"
		}
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b), nil
}

func sniffImage(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF87a")), bytes.HasPrefix(b, []byte("GIF89a")):
		return "image/gif"
	case bytes.HasPrefix(b, []byte("BM")):
		return "image/bmp"
	}
	return ""
}

func convertImage(path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var tries [][]string
	for _, im := range []string{"magick", "convert"} {
		if _, err := exec.LookPath(im); err == nil {
			tries = append(tries, []string{im, path + "[0]", "-auto-orient", "-resize", "1600x1600>", "-quality", "88", "jpeg:-"})
			break
		}
	}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		tries = append(tries, []string{"ffmpeg", "-v", "error", "-i", path, "-frames:v", "1",
			"-vf", "scale='min(1600,iw)':'min(1600,ih)':force_original_aspect_ratio=decrease", "-q:v", "3", "-f", "image2pipe", "-vcodec", "mjpeg", "-"})
	}
	if len(tries) == 0 {
		return nil, errors.New("no converter found")
	}
	var last error
	for _, t := range tries {
		out, err := exec.CommandContext(ctx, t[0], t[1:]...).Output()
		if err == nil && sniffImage(out) == "image/jpeg" {
			return out, nil
		}
		last = err
		if last == nil {
			last = errors.New(t[0] + " gave no image")
		}
	}
	return nil, last
}

// PasteImage saves an image from the Wayland or X11 clipboard to dir and returns its path,
// or "" when the clipboard holds no image.
func PasteImage(dir string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var data []byte
	sub := "png" // clipboard type, for the file extension of formats sniffImage does not know
	if _, err := exec.LookPath("wl-paste"); err == nil && os.Getenv("WAYLAND_DISPLAY") != "" {
		types, _ := exec.CommandContext(ctx, "wl-paste", "--list-types").Output()
		typ := ""
		for _, t := range strings.Fields(string(types)) {
			if strings.HasPrefix(t, "image/") && (typ == "" || t == "image/png") {
				typ = t
			}
		}
		if typ == "" {
			return "", nil
		}
		sub = strings.TrimPrefix(typ, "image/")
		if data, err = exec.CommandContext(ctx, "wl-paste", "--no-newline", "--type", typ).Output(); err != nil {
			return "", err
		}
	} else if _, err := exec.LookPath("xclip"); err == nil {
		types, _ := exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-t", "TARGETS", "-o").Output()
		if !strings.Contains(string(types), "image/png") {
			return "", nil
		}
		if data, err = exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-t", "image/png", "-o").Output(); err != nil {
			return "", err
		}
	} else {
		return "", nil
	}
	if len(data) == 0 {
		return "", nil
	}
	ext := ".png"
	switch sniffImage(data) {
	case "image/jpeg":
		ext = ".jpg"
	case "image/gif":
		ext = ".gif"
	case "image/bmp":
		ext = ".bmp"
	case "":
		ext = "." + sub
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "paste-"+time.Now().Format("20060102-150405")+ext)
	return p, os.WriteFile(p, data, 0o600)
}
