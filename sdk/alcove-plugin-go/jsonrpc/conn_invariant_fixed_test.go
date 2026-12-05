package jsonrpc

// 已修复的反例（原来需要 invariants_cex 标签）。
//
// SDK-4（已修复：Serve 对严格解码失败的响应帧用 salvageResponse 按 id 交给对应的
// Call，error 字段不合法时得到 CodeInternal 错误）。原反例：id 匹配的响应帧应当结束对应的 Call。若响应的 error 字段不是
// 合法的 Error 对象（例如字符串，或 code 不是整数），json.Unmarshal 整帧失败，
// Serve 把这一行当成"非 JSON"丢弃，Call 一直等到 ctx 截止（没有截止就永远挂起）。

import (
	"bufio"
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestInvariantCexMalformedErrorHangsCall(t *testing.T) {
	for _, bad := range []string{`"boom"`, `{"code":"E1","message":"x"}`, `{"code":1.5,"message":"x"}`} {
		a, b := net.Pipe()
		c := New(a, a, nil)
		go c.Serve(context.Background())
		go func() {
			sc := bufio.NewScanner(b)
			sc.Scan() // the request, id 1
			b.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":` + bad + "}\n"))
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err := c.Call(ctx, "m", nil, nil)
		cancel()
		a.Close()
		b.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error=%s：响应已到达，Call 却等到超时（%v）", bad, err)
		}
	}
}

// SDK-5（已修复：截止时写已经完成就不关流；写在 abortGrace 之后仍未完成才当作
// 卡住关流）。原反例：Call 的注释说截止时关闭整条流是为了"对端不读时卡住的写"。但第一个
// select 同时等 sent 和 ctx.Done：写已经完整送达（对端甚至已处理）之后、sent 被
// 选中之前 ctx 被取消，select 随机选中 ctx.Done，abort() 关掉整条连接，其他所有
// 调用随之失败。这里用一个写完后立刻取消 ctx 的 writer 让两个分支同时就绪；
// 每次有 1/2 概率命中，64 次全部躲过的概率是 2^-64。
type cancelAfterWrite struct {
	w      *ubuf
	cancel func()
}

func (c *cancelAfterWrite) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if c.cancel != nil {
		c.cancel()
	}
	return n, err
}
func (c *cancelAfterWrite) Close() error { return c.w.Close() }

func TestInvariantCexCancelAfterWriteAbortsStream(t *testing.T) {
	aborted := 0
	for i := 0; i < 64; i++ {
		in, out := newUbuf(), newUbuf()
		cw := &cancelAfterWrite{w: out}
		c := New(in, cw, nil)
		go c.Serve(context.Background())
		ctx, cancel := context.WithCancel(context.Background())
		cw.cancel = cancel
		err := c.Call(ctx, "m", nil, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		cw.cancel = nil
		if c.Notify("still-there", nil) != nil {
			aborted++
		}
		in.Close()
	}
	if aborted > 0 {
		t.Errorf("64 次中 %d 次：请求已完整写出后取消 ctx，整条连接被 abort 关闭", aborted)
	}
}
