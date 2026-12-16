package main

import (
	"testing"
	"time"
)

// 事件驱动：condForce 立即评估、对应事件源启用时条件等待
// 拉长到兜底 5 分钟、未启用时沿用 15 秒兜底。
func TestEventDrivenCondForceAndFallback(t *testing.T) {
	d := newTestDaemon(t)
	f := d.features()
	d.mu.Lock()
	f.lastCondTick = time.Now()
	d.mu.Unlock()
	d.condForce.Store(true)
	d.featureTick(time.Now())
	if d.condForce.Load() {
		t.Fatal("condForce 应被 featureTick 消费")
	}
	// 事件源启用：nextFeatureWait 条件兜底 >= 5 分钟量级
	d.mu.Lock()
	d.cfg.Services = append(d.cfg.Services, Service{ID: "w", Name: "w", Kind: "app", CondWifiSSID: "x"})
	d.envWifiOn = true
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w < 4*time.Minute {
		t.Fatalf("事件驱动兜底等待应约 5 分钟，得到 %v", w)
	}
	d.mu.Lock()
	d.envWifiOn = false
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w > time.Minute {
		t.Fatalf("无事件源应沿用 15 秒兜底，得到 %v", w)
	}
}
