package browserworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
	"os"
	"strings"
)

// Artifact is a staged file that has been read in full and matched the size and
// SHA-256 its file-staged event reported.
type Artifact struct {
	TaskID string
	// FileID is the worker's internal name for the file inside the task folder.
	FileID string
	Bytes  int64
	SHA256 string
}

// VerifyArtifact reads a staged file through the rooted spool and checks its size
// and SHA-256 against the file-staged event. It writes nothing.
func (c *Client) VerifyArtifact(ctx context.Context, taskID string, staged Event) (Artifact, error) {
	return c.CopyArtifact(ctx, taskID, staged, io.Discard)
}

// CopyArtifact streams a staged file into dst while checking it, so the bytes
// written are the bytes that were verified. On any error dst has received a partial
// or mismatched copy and the caller must discard it; nothing is committed here.
// An error from dst itself is returned unchanged; every other error is an *Error.
//
// Only the path this package derives from taskID and the event's file id is opened:
// <spool>/<taskID>/i####-f###. The event's own path text must equal that derivation.
// The file must be a regular file inside the spool root; links are not followed
// outside it, and a link, directory or device in its place is refused.
func (c *Client) CopyArtifact(ctx context.Context, taskID string, staged Event, dst io.Writer) (Artifact, error) {
	if c.spool == nil {
		return Artifact{}, configError("The browser worker spool directory is not configured.")
	}
	if !taskIDPattern.MatchString(taskID) {
		return Artifact{}, requestError("The task id is not valid.")
	}
	fileID, ok := strings.CutPrefix(staged.RelativeStagedPath, taskID+"/")
	if staged.Type != EventFileStaged || staged.TaskID != taskID || !ok || !fileIDPattern.MatchString(fileID) {
		return Artifact{}, requestError("The staged file does not belong to this task.")
	}
	if staged.Bytes < 0 || staged.Bytes == math.MaxInt64 || !sha256Pattern.MatchString(staged.SHA256) {
		return Artifact{}, requestError("The staged file has no valid size or SHA-256.")
	}
	if dst == nil {
		return Artifact{}, requestError("A destination writer is required.")
	}

	// Rebuilt from validated parts; the event's text is not used as a path.
	name := taskID + "/" + fileID
	folder, err := c.spool.Lstat(taskID)
	if err != nil || !folder.IsDir() || folder.Mode()&os.ModeSymlink != 0 {
		return Artifact{}, artifactError("The task's spool folder is missing or is not a plain folder.")
	}
	before, err := c.spool.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return Artifact{}, artifactError("The staged file is missing or is not a regular file.")
	}
	file, err := c.spool.Open(name)
	if err != nil {
		return Artifact{}, artifactError("The staged file could not be opened.")
	}
	defer file.Close()
	// Checked again on the open handle: this is the file that is actually read.
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return Artifact{}, artifactError("The staged file is not a regular file.")
	}
	if opened.Size() != staged.Bytes {
		return Artifact{}, artifactError("The staged file's size does not match what the worker reported.")
	}

	hash := sha256.New()
	// One byte past the expected size is enough to detect a file that grew.
	source := &contextReader{ctx: ctx, reader: io.LimitReader(file, staged.Bytes+1)}
	target := &trackedWriter{writer: dst}
	written, err := io.Copy(io.MultiWriter(hash, target), source)
	if err != nil {
		switch {
		case target.err != nil:
			// The caller's own writer failed; that is not a fault of the staged file.
			return Artifact{}, target.err
		case ctx.Err() != nil:
			return Artifact{}, transportError(ctx, ctx.Err())
		default:
			return Artifact{}, artifactError("The staged file could not be read in full.")
		}
	}
	if written != staged.Bytes {
		return Artifact{}, artifactError("The staged file's size does not match what the worker reported.")
	}
	if hex.EncodeToString(hash.Sum(nil)) != staged.SHA256 {
		return Artifact{}, artifactError("The staged file's SHA-256 does not match what the worker reported.")
	}
	return Artifact{TaskID: taskID, FileID: fileID, Bytes: written, SHA256: staged.SHA256}, nil
}

// trackedWriter remembers the destination's own failure so it can be returned unchanged.
type trackedWriter struct {
	writer io.Writer
	err    error
}

func (w *trackedWriter) Write(data []byte) (int, error) {
	count, err := w.writer.Write(data)
	if err != nil && w.err == nil {
		w.err = err
	}
	return count, err
}

// contextReader stops a long copy when the context ends.
type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}
