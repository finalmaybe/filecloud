package clientapp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"sync"

	"github.com/mingming-cn/filecloud/internal/object"
)

const (
	maxHashWorkers   = 4
	parallelHashSize = maxHashWorkers * object.MaxBlockSize
)

// Only a single-file replacement stages before capture. Multi-path plans
// must prefetch everything because their source names can already be gone.
func prefetchCheckout(ctx context.Context, options *bindOptions, paths []checkoutPath, stable worktreeSnapshot) error {
	if options.syncFileReplacement != "" && len(paths) != 0 && paths[len(paths)-1].size >= parallelHashSize {
		if options.delta == nil {
			// Previously admitted replacement. A completed temp or installed file
			// is verified directly, and a partial write fetches missing blocks on demand.
			return nil
		}
		prior := options.delta.captures[options.syncFileReplacement]
		for _, obj := range stable.objects {
			if obj.kind == "files" && obj.id == prior.id {
				base, err := object.VerifyFile(obj.data, prior.id)
				if err != nil {
					return err
				}
				options.replacementBase = base.Blocks
				break
			}
		}
	}
	return downloadMaterializedFiles(ctx, *options, paths, stable)
}

func (options bindOptions) sharesBlock(index int, id string) bool {
	return index < len(options.replacementBase) && options.replacementBase[index] == id
}

func openReplacementSource(parent *os.File, path string) *os.File {
	_, name := splitFSActionPath(path)
	f, info, err := openScannableAt(parent, name, path)
	if err != nil {
		return nil
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil
	}
	return f
}

func replacementBlock(source *os.File, offset int64, buf []byte, id string) []byte {
	if _, err := source.ReadAt(buf, offset); err != nil || object.ID(buf) != id {
		return nil
	}
	return buf
}

var zeroExtent [64 << 10]byte

// A later WriteAt extends a fresh file through a zero-filled gap. Only omit
// complete extents at the end of a verified block, never the file's last block.
func sparseBlockPrefix(block []byte) []byte {
	for len(block) >= len(zeroExtent) && bytes.Equal(block[len(block)-len(zeroExtent):], zeroExtent[:]) {
		block = block[:len(block)-len(zeroExtent)]
	}
	return block
}

// Each reader hashes a contiguous range into its own part of the manifest.
// Cap the working set at four blocks, independent of file size and CPU count.
func largeFileBlocks(ctx context.Context, file *os.File, size int64) ([]string, error) {
	if size > object.MaxFileSize {
		return nil, object.ErrPayloadTooLarge
	}
	blocks := make([]string, (size+object.MaxBlockSize-1)/object.MaxBlockSize)
	workers := min(maxHashWorkers, runtime.GOMAXPROCS(0))
	var group sync.WaitGroup
	var errs [maxHashWorkers]error
	for worker := range workers {
		group.Go(func() {
			buf := make([]byte, object.MaxBlockSize)
			for i := len(blocks) * worker / workers; i < len(blocks)*(worker+1)/workers; i++ {
				if err := ctx.Err(); err != nil {
					errs[worker] = err
					return
				}
				offset := int64(i) * object.MaxBlockSize
				chunk := buf[:min(size-offset, object.MaxBlockSize)]
				if _, err := file.ReadAt(chunk, offset); err != nil {
					errs[worker] = err
					return
				}
				blocks[i] = object.ID(chunk)
			}
		})
	}
	group.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &unstableWorktreeError{file.Name(), "file shortened during verification"}
		}
		return nil, err
	}
	var extra [1]byte
	if n, err := file.ReadAt(extra[:], size); n != 0 {
		return nil, &unstableWorktreeError{file.Name(), "file grew during verification"}
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return blocks, nil
}

func verifyCheckoutBlocks(ctx context.Context, file *os.File, expected object.File) error {
	if expected.Size >= parallelHashSize {
		blocks, err := largeFileBlocks(ctx, file, expected.Size)
		if err != nil || !equalStrings(blocks, expected.Blocks) {
			return errors.Join(errors.New("checkout file content changed"), err)
		}
		return nil
	}
	buffer := make([]byte, min(object.MaxBlockSize, expected.Size))
	for i, blockID := range expected.Blocks {
		size := min(object.MaxBlockSize, expected.Size-int64(i)*object.MaxBlockSize)
		n, err := io.ReadFull(file, buffer[:size])
		if err != nil || object.ID(buffer[:n]) != blockID {
			return errors.Join(errors.New("checkout file content changed"), err)
		}
	}
	var extra [1]byte
	if n, err := file.Read(extra[:]); n != 0 || !errors.Is(err, io.EOF) {
		return errors.New("checkout file size changed")
	}
	return nil
}

// Recovery checks compare against a known FileId, never discover new content.
// A stamp is valid only for this checkout. Renaming generally changes ctime,
// so the first check of the new name reads and verifies the bytes again.
func (root *openedWorktree) recoveryFileID(ctx context.Context, file *os.File, info os.FileInfo) (string, error) {
	before, err := stateOf(file)
	if err != nil {
		return "", err
	}
	var stamp string
	if !verifyCachedBytes && before.size >= parallelHashSize && root.recoveryChecks != nil {
		stamp = scanStamp(before)
	}
	if stamp == "" {
		snapshot := worktreeSnapshot{blocks: make(map[string]blockSource)}
		return scanRegularFile(file, file.Name(), info, &snapshot)
	}
	if id, ok := root.recoveryChecks[stamp]; ok {
		return id, nil
	}
	if err := prepareScanVerification(file); err != nil {
		return "", err
	}
	blocks, err := largeFileBlocks(ctx, file, before.size)
	if err != nil {
		return "", err
	}
	after, err := stateOf(file)
	if err != nil || !sameState(before, after) {
		return "", errors.Join(errors.New("recovery file changed during verification"), err)
	}
	_, id, err := canonicalFile(file.Name(), before.size, blocks)
	if err != nil {
		return "", err
	}
	root.recoveryChecks[stamp] = id
	return id, nil
}
