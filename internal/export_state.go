package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

type fileIdentity struct {
	Device uint64
	Inode  uint64
}

func identity(info fs.FileInfo) fileIdentity {
	stat := info.Sys().(*syscall.Stat_t)
	return fileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}
}

type fileStamp struct {
	Identity fileIdentity
	Bytes    int64
	Modified int64
}

func stamp(info fs.FileInfo) fileStamp {
	return fileStamp{identity(info), info.Size(), info.ModTime().UnixNano()}
}

type managedOutput struct {
	Stamp fileStamp
	Hash  string
}

type managedExport struct {
	Source   string
	Target   string
	Action   exportAction
	Profile  string
	Media    fileStamp
	Metadata string
	Output   managedOutput
}

type archiveIdentity struct {
	Version       int
	Source        string
	Destination   string
	SourceID      fileIdentity
	DestinationID fileIdentity
}

type exportTransaction struct {
	Target string
	Before *managedOutput
	After  *managedExport
}

func exportStatePath(destination string) string {
	return filepath.Join(filepath.Dir(destination), "."+filepath.Base(destination)+".mobile-media")
}

func existingExportState(destination string) bool {
	_, err := os.Lstat(exportStatePath(destination))
	return !errors.Is(err, fs.ErrNotExist)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fingerprint(path string) (managedOutput, error) {
	file, err := os.Open(path)
	if err != nil {
		return managedOutput{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return managedOutput{}, err
	}
	if !info.Mode().IsRegular() {
		return managedOutput{}, fmt.Errorf("not a regular file: %q", path)
	}
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return managedOutput{}, err
	}
	after, err := file.Stat()
	if err != nil {
		return managedOutput{}, err
	}
	if stamp(info) != stamp(after) {
		return managedOutput{}, fmt.Errorf("file changed while reading %q", path)
	}
	return managedOutput{stamp(info), hex.EncodeToString(h.Sum(nil))}, nil
}

func readStateJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("read %q: %w", path, err)
	}
	return nil
}

func writeStateJSON(path string, value any) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	err = json.NewEncoder(temp).Encode(value)
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func lockExportState(state string, readOnly bool) (*os.File, error) {
	var file *os.File
	var err error
	mode := syscall.LOCK_SH
	if readOnly {
		file, err = os.Open(filepath.Join(state, "lock"))
	} else {
		mode = syscall.LOCK_EX
		file, err = os.OpenFile(filepath.Join(state, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	}
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), mode|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock mobile archive: %w", err)
	}
	return file, nil
}

func openIncrementalArchive(state, source, destination string, readOnly bool) (*os.File, error) {
	info, err := os.Lstat(state)
	if errors.Is(err, fs.ErrNotExist) && !readOnly {
		if err := os.MkdirAll(state, 0700); err != nil {
			return nil, err
		}
		info, err = os.Lstat(state)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("export state is not a directory: %q", state)
	}
	lock, err := lockExportState(state, readOnly)
	if err != nil {
		return nil, err
	}
	if err := checkArchiveIdentity(state, source, destination, readOnly); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func checkArchiveIdentity(state, source, destination string, readOnly bool) error {
	path := filepath.Join(state, "archive.json")
	var stored archiveIdentity
	err := readStateJSON(path, &stored)
	first := errors.Is(err, fs.ErrNotExist) && !readOnly
	if err != nil && !first {
		return err
	}
	if first {
		if err := os.MkdirAll(destination, 0755); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(state, "records"), 0700); err != nil {
			return err
		}
		records, err := os.ReadDir(filepath.Join(state, "records"))
		if err != nil {
			return err
		}
		if len(records) != 0 {
			return errors.New("archive identity is missing but ownership records exist")
		}
	}
	actual, err := identifyArchive(source, destination)
	if err != nil {
		return err
	}
	if first {
		return writeStateJSON(path, actual)
	}
	if actual != stored {
		return errors.New("export source or destination identity changed; refusing to reuse archive state")
	}
	return nil
}

func identifyArchive(source, destination string) (archiveIdentity, error) {
	sourceInfo, err := os.Lstat(source)
	if err != nil {
		return archiveIdentity{}, fmt.Errorf("check export source: %w", err)
	}
	destinationInfo, err := os.Lstat(destination)
	if err != nil {
		return archiveIdentity{}, fmt.Errorf("check mobile archive: %w", err)
	}
	if !sourceInfo.IsDir() || !destinationInfo.IsDir() {
		return archiveIdentity{}, errors.New("archive source and destination must be directories")
	}
	return archiveIdentity{1, source, destination, identity(sourceInfo), identity(destinationInfo)}, nil
}

func recordPath(state, target string) string {
	return filepath.Join(state, "records", digest([]byte(target))+".json")
}

func loadRecords(state string) (map[string]managedExport, error) {
	entries, err := os.ReadDir(filepath.Join(state, "records"))
	if err != nil {
		return nil, err
	}
	records := make(map[string]managedExport)
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		var record managedExport
		path := filepath.Join(state, "records", entry.Name())
		if err := readStateJSON(path, &record); err != nil {
			return nil, err
		}
		if !filepath.IsLocal(record.Target) || record.Target == "." || !filepath.IsLocal(record.Source) ||
			path != recordPath(state, record.Target) || record.Output.Hash == "" {
			return nil, fmt.Errorf("invalid export record %q", path)
		}
		records[record.Target] = record
	}
	return records, nil
}

func pendingPath(state string) string { return filepath.Join(state, "pending.json") }

func finishExportTransaction(state string, pending exportTransaction) error {
	path := recordPath(state, pending.Target)
	if pending.After == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := syncDirectory(filepath.Dir(path)); err != nil {
			return err
		}
	} else if err := writeStateJSON(path, pending.After); err != nil {
		return err
	}
	return clearPendingExport(state)
}

func clearPendingExport(state string) error {
	if err := os.Remove(pendingPath(state)); err != nil {
		return err
	}
	return syncDirectory(state)
}

func recoverExportTransaction(state, destination string, readOnly bool) error {
	var pending exportTransaction
	if err := readStateJSON(pendingPath(state), &pending); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if readOnly {
		return fmt.Errorf("an interrupted export needs recovery; run --export")
	}
	if !filepath.IsLocal(pending.Target) || pending.Target == "." ||
		pending.After != nil && pending.After.Target != pending.Target {
		return fmt.Errorf("invalid pending export target %q", pending.Target)
	}
	current, err := currentOutput(destination, pending.Target)
	if err != nil {
		return err
	}
	if pending.After == nil && current == nil ||
		pending.After != nil && current != nil && current.Hash == pending.After.Output.Hash {
		if pending.After != nil {
			pending.After.Output = *current
		}
		return finishExportTransaction(state, pending)
	}
	if pending.Before == nil && current == nil ||
		pending.Before != nil && current != nil && current.Hash == pending.Before.Hash {
		return clearPendingExport(state)
	}
	return fmt.Errorf("cannot recover %q because the destination changed", pending.Target)
}
