package engine

import (
	"context"
	"errors"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

// maxFolders bounds one listing; a folder with more says so instead of stalling the page.
const maxFolders = 5000

// openFolder checks that every part of a folder inside a root is a plain directory, as a
// download requires, and opens it. "" is the root itself.
func openFolder(root *os.Root, folder string) (*os.File, error) {
	if folder == "" {
		return root.Open(".")
	}
	if err := pathguard.Relative(folder); err != nil {
		return nil, validation(map[string]string{"path": err.Error()})
	}
	for at, part := "", folder; part != ""; {
		var segment string
		segment, part, _ = strings.Cut(part, "/")
		at = path.Join(at, segment)
		info, err := root.Lstat(at)
		if errors.Is(err, os.ErrNotExist) {
			return nil, store.ErrNotFound
		}
		if err != nil {
			return nil, fail("unavailable", "This folder could not be read. Check its permissions on the server.")
		}
		if !info.IsDir() {
			return nil, validation(map[string]string{"path": "This is not a folder that downloads can go into."})
		}
	}
	return root.Open(folder)
}

// ListFolders names the folders inside one folder of a storage location. Files are not
// listed: the owner is choosing a place, and file names are nobody else's business.
func (e *Engine) ListFolders(ctx context.Context, p auth.Principal, rootID, folder string) (model.FolderList, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.FolderList{}, err
	}
	root, _, _, err := e.rootWithBinding(rootID, nil)
	if err != nil {
		return model.FolderList{}, err
	}
	folder = model.CleanFolder(folder)
	directory, err := openFolder(root, folder)
	if err != nil {
		return model.FolderList{}, err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(-1)
	if err != nil {
		return model.FolderList{}, fail("unavailable", "This folder could not be read. Check its permissions on the server.")
	}
	out := model.FolderList{RootID: rootID, Path: folder, Folders: []model.Folder{}}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(strings.ToLower(entry.Name()), ".filebridge3-") {
			continue
		}
		// A name FileBridge cannot write to on every system is shown, but not offered.
		out.Folders = append(out.Folders, model.Folder{Name: entry.Name(), Usable: pathguard.Relative(entry.Name()) == nil})
	}
	sort.Slice(out.Folders, func(i, j int) bool {
		a, b := strings.ToLower(out.Folders[i].Name), strings.ToLower(out.Folders[j].Name)
		if a == b {
			return out.Folders[i].Name < out.Folders[j].Name
		}
		return a < b
	})
	if len(out.Folders) > maxFolders {
		out.Folders, out.Truncated = out.Folders[:maxFolders], true
	}
	return out, nil
}

// CreateFolder makes one new folder inside an existing one and returns its path.
func (e *Engine) CreateFolder(ctx context.Context, p auth.Principal, rootID, parent, name string) (model.FolderCreated, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.FolderCreated{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, `/\{}`) {
		return model.FolderCreated{}, validation(map[string]string{"name": "Enter one folder name, without slashes or braces."})
	}
	if err := pathguard.Relative(name); err != nil {
		return model.FolderCreated{}, validation(map[string]string{"name": "This name cannot be used: " + err.Error() + "."})
	}
	root, _, _, err := e.rootWithBinding(rootID, nil)
	if err != nil {
		return model.FolderCreated{}, err
	}
	parent = model.CleanFolder(parent)
	directory, err := openFolder(root, parent)
	if err != nil {
		return model.FolderCreated{}, err
	}
	directory.Close()
	target := path.Join(parent, name)
	if err = drive.CheckExistingName(root, target); err != nil {
		return model.FolderCreated{}, validation(map[string]string{"name": "A folder or file here has the same name in different capitals. Use that one, or choose another name."})
	}
	// The same mode a download uses for the folders it makes.
	err = root.Mkdir(target, transfer.FolderMode)
	if err == nil {
		_ = root.Chmod(target, transfer.FolderMode) // the umask may have cut it down
	}
	if errors.Is(err, os.ErrExist) {
		return model.FolderCreated{}, validation(map[string]string{"name": "This name already exists here."})
	}
	if err != nil {
		return model.FolderCreated{}, fail("unavailable", "The folder could not be created. Check the permissions and free space on the server.")
	}
	return model.FolderCreated{RootID: rootID, Path: target}, nil
}
