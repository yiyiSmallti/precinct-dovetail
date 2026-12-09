package host

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// safeName is what an input id may be to name its attachment folder as is.
var safeName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)

// keepAttachments copies an input's files into attachments/<input>/ in the
// bot workspace and returns them as the lines the main Session reads: the
// name and the copy's absolute path. Copying again (Alcove resends an input
// it got no answer for) overwrites the same files.
//
// With more than one file each copy is named <n>-<name> by its position:
// names that differ only in case (Report.txt, report.txt) or Unicode form
// are one file on the default macOS and Windows file systems, so names are
// kept apart by their numbers, never by comparing them.
func (h *Host) keepAttachments(id string, files []Attachment) (string, error) {
	folder := id
	if !safeName.MatchString(folder) || folder == "." || folder == ".." {
		sum := sha256.Sum256([]byte(id))
		folder = hex.EncodeToString(sum[:8])
	}
	dir, err := filepath.Abs(filepath.Join(h.cfg.BotDir, "attachments", folder))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("keeping attachments: %w", err)
	}
	var lines []string
	for i, f := range files {
		name := filepath.Base(strings.TrimSpace(f.Name))
		if name == "" || name == "." || name == ".." || name == string(filepath.Separator) {
			name = filepath.Base(f.Path)
		}
		file := name
		if len(files) > 1 {
			prefix := fmt.Sprintf("%d-", i+1)
			file = prefix + fitName(name, maxNameBytes-len(prefix))
		}
		dst := filepath.Join(dir, file)
		if err := copyAttachment(f.Path, dst); err != nil {
			return "", fmt.Errorf("attachment %s: %w", name, err)
		}
		lines = append(lines, "- "+name+" — "+dst)
	}
	return strings.Join(lines, "\n"), nil
}

// maxNameBytes is the longest file name component the common file systems
// take: 255 bytes on ext4 and APFS; NTFS counts 255 UTF-16 units, and a
// name never has more of those than UTF-8 bytes.
const maxNameBytes = 255

// fitName shortens name to at most max bytes, cutting the stem at a whole
// character and keeping a short extension, so a prefixed copy can still be
// stored; a name that fits is returned as is.
func fitName(name string, max int) string {
	if len(name) <= max {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) > 16 || len(ext) >= max {
		ext = ""
	}
	stem := name[:len(name)-len(ext)]
	room := max - len(ext)
	for room > 0 && !utf8.RuneStart(stem[room]) {
		room--
	}
	return stem[:room] + ext
}

// copyAttachment copies one regular file of at most maxAttachmentSize bytes.
func copyAttachment(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", src)
	}
	if info.Size() > maxAttachmentSize {
		return fmt.Errorf("%d bytes; at most %d can be attached", info.Size(), maxAttachmentSize)
	}
	// A fresh temporary file: a predictable name could be another
	// attachment's.
	out, err := os.CreateTemp(filepath.Dir(dst), ".attaching-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	_, err = io.Copy(out, io.LimitReader(in, maxAttachmentSize+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
