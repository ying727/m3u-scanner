package ffprobe

// Semaphore concurrency tests verifying InitConcurrency capacity changes.

import (
	"context"
	"sync"
	"testing"
	"time"
)

// 换容量的 InitConcurrency 之后，旧令牌应归还原 channel，新 channel 独立计数。
func TestSemaphoreReleaseAfterResize(t *testing.T) {
	InitConcurrency(2)
	r1, ok1 := acquireSemaphore(context.Background())
	r2, ok2 := acquireSemaphore(context.Background())
	if !ok1 || !ok2 {
		t.Fatal("容量 2 应能获取两个令牌")
	}

	// 换容量：已持有的令牌属于旧 channel
	InitConcurrency(5)
	r1()
	r2()

	// 新 channel 容量 5，应能拿满 5 个令牌
	releases := make([]func(), 0, 5)
	for i := 0; i < 5; i++ {
		r, ok := acquireSemaphore(context.Background())
		if !ok {
			t.Fatalf("新容量下第 %d 个令牌获取失败", i+1)
		}
		releases = append(releases, r)
	}

	// 第 6 个应被限流（用已取消的 context 立即失败而不是挂死）
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := acquireSemaphore(ctx); ok {
		t.Error("超过容量后不应再获取到令牌")
	}

	for _, r := range releases {
		r()
	}
}

// acquire 在 context 取消时应立刻返回 false，不阻塞。
func TestSemaphoreAcquireHonorsContext(t *testing.T) {
	InitConcurrency(1)
	r, ok := acquireSemaphore(context.Background())
	if !ok {
		t.Fatal("应能获取唯一令牌")
	}
	defer r()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := acquireSemaphore(ctx); ok {
		t.Error("容量占满且 context 已取消时不应获取成功")
	}
}

// 高并发 acquire/release 不应死锁（配合 -race 检测数据竞争）。
func TestSemaphoreConcurrentAcquireRelease(t *testing.T) {
	InitConcurrency(4)
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if r, ok := acquireSemaphore(ctx); ok {
				r()
			}
		}()
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("信号量高并发下疑似死锁")
	}
}
