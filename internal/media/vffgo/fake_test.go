package vffgo

import (
	"context"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// fakeBackend 测试用 Backend 实现：各能力可按需注入回调，未注入时返回空值。
type fakeBackend struct {
	fetch  func(ctx context.Context, src Source, start, end int64) ([]byte, int64, int64, error)
	dec    Decryptor
	parsed func(ctx context.Context, src Source) (*mp4box.ParsedMp4, error)
	lookup func(token string) (Source, bool)
	admit  func(src Source) (bool, int, string)
	logf   func(format string, args ...any)
}

func (f *fakeBackend) FetchSource(ctx context.Context, src Source, start, end int64) ([]byte, int64, int64, error) {
	if f.fetch != nil {
		return f.fetch(ctx, src, start, end)
	}
	return nil, 0, 0, nil
}

func (f *fakeBackend) Decryptor(keyHex string) (Decryptor, error) { return f.dec, nil }

func (f *fakeBackend) ParsedMoov(ctx context.Context, src Source) (*mp4box.ParsedMp4, error) {
	if f.parsed != nil {
		return f.parsed(ctx, src)
	}
	return nil, nil
}

func (f *fakeBackend) LookupSource(token string) (Source, bool) {
	if f.lookup != nil {
		return f.lookup(token)
	}
	return Source{}, false
}

func (f *fakeBackend) Admit(src Source) (bool, int, string) {
	if f.admit != nil {
		return f.admit(src)
	}
	return true, 0, ""
}

func (f *fakeBackend) Logf(format string, args ...any) {
	if f.logf != nil {
		f.logf(format, args...)
	}
}
