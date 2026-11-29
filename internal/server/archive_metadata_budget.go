package server

import (
	"context"
	"errors"
	"os"
)

// Only private archive stage files use this helper. The caller owns the
// owner's media gate and has reconciled the quota after creating the stage.
// The old inode and temporary replacement coexist until rename, so check
// the entire new size before writing, then credit the replaced pathname.
func writeBudgetedArchiveFile(ctx context.Context, path string, data []byte) error {
	release, err := acquireMediaDiskWriteFor(ctx, int64(len(data)))
	if err != nil {
		return err
	}
	defer release()
	b, _ := ctx.Value(storageBudgetKey{}).(*storageBudget)
	if b == nil {
		return writeAtomic(path, data)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	oldSize, err := budgetedArchiveFileSize(path)
	if err != nil {
		return err
	}
	if err := b.checkLocked(int64(len(data))); err != nil {
		return err
	}
	if err := writeAtomic(path, data); err != nil {
		return err
	}
	b.used += int64(len(data))
	b.used -= min(b.used, oldSize)
	return nil
}

func budgetedArchiveFileSize(path string) (int64, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Size() < 0 {
		return 0, errors.New("необычный тип файла метаданных архива")
	}
	return info.Size(), nil
}

// Switching compression formats removes a different stage pathname. Credit
// it only after successful removal, never credit the live hardlink.
func removeBudgetedArchiveFile(ctx context.Context, path string) error {
	release, err := acquireMediaDiskWrite(ctx)
	if err != nil {
		return err
	}
	defer release()
	b, _ := ctx.Value(storageBudgetKey{}).(*storageBudget)
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
	}
	size, err := budgetedArchiveFileSize(path)
	if err != nil {
		return err
	}
	if err := os.Remove(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if b != nil {
		b.used -= min(b.used, size)
	}
	return nil
}
