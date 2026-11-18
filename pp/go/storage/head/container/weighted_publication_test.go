package container_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/storage/head/container"
)

func (s *WeightedSuite) TestCanceledReplacePreservesHeadAndUnblocksAdmission() {
	synctest.Test(s.T(), func(t *testing.T) {
		ctx := context.Background()
		oldHead := &testHead{c: 2}
		c := container.NewWeighted(oldHead, 1)
		release := make(chan struct{})
		defer close(release)
		admitted := make(chan *testHead, 1)
		finished := make(chan error, 1)
		go func() {
			finished <- c.With(ctx, func(h *testHead) error {
				admitted <- h
				<-release
				return nil
			})
		}()
		synctest.Wait()
		require.Same(t, oldHead, <-admitted)

		replaceCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		replaced := make(chan error, 1)
		go func() { replaced <- c.ReplaceWith(replaceCtx, &testHead{c: 1}, commitReplacement) }()
		synctest.Wait()
		require.Empty(t, replaced)

		queued := make(chan *testHead, 1)
		queuedDone := make(chan error, 1)
		go func() {
			queuedDone <- c.With(ctx, func(h *testHead) error {
				queued <- h
				return nil
			})
		}()
		synctest.Wait()
		require.Empty(t, queued)
		require.Same(t, oldHead, c.Get())

		cancel()
		synctest.Wait()
		require.ErrorIs(t, <-replaced, context.Canceled)
		require.NoError(t, <-queuedDone)
		require.Same(t, oldHead, <-queued)
		require.Same(t, oldHead, c.Get())
		require.Empty(t, finished)

		release <- struct{}{}
		synctest.Wait()
		require.NoError(t, <-finished)
		var actualHead *testHead
		require.NoError(t, c.With(ctx, func(h *testHead) error {
			actualHead = h
			return nil
		}))
		require.Same(t, oldHead, actualHead)
	})
}

//revive:disable-next-line:cognitive-complexity // this is test.
func (s *WeightedSuite) TestReplaceResizesAdmission() {
	for _, tc := range []struct {
		name string
		old  int64
		next int64
	}{
		{name: "shrink", old: 3, next: 1},
		{name: "grow", old: 1, next: 3},
	} {
		s.Run(tc.name, func() {
			synctest.Test(s.T(), func(t *testing.T) {
				ctx := context.Background()
				oldHead := &testHead{c: tc.old}
				newHead := &testHead{c: tc.next}
				c := container.NewWeighted(oldHead, 1)
				releaseOld := make(chan struct{})
				defer close(releaseOld)
				oldAdmitted := make(chan *testHead, 1)
				oldDone := make(chan error, 1)
				go func() {
					oldDone <- c.With(ctx, func(h *testHead) error {
						oldAdmitted <- h
						<-releaseOld
						return nil
					})
				}()
				synctest.Wait()
				require.Same(t, oldHead, <-oldAdmitted)

				replaced := make(chan error, 1)
				go func() { replaced <- c.ReplaceWith(ctx, newHead, commitReplacement) }()
				synctest.Wait()
				require.Empty(t, replaced)

				admitted := make(chan *testHead, tc.next+1)
				done := make(chan error, tc.next+1)
				release := make(chan struct{})
				defer close(release)
				for range tc.next + 1 {
					go func() {
						done <- c.With(ctx, func(h *testHead) error {
							admitted <- h
							<-release
							return nil
						})
					}()
				}
				synctest.Wait()
				require.Empty(t, admitted)
				require.Same(t, oldHead, c.Get())

				releaseOld <- struct{}{}
				synctest.Wait()
				require.NoError(t, <-oldDone)
				require.NoError(t, <-replaced)
				require.Len(t, admitted, int(tc.next))
				for range tc.next {
					require.Same(t, newHead, <-admitted)
				}
				require.Empty(t, done)

				release <- struct{}{}
				synctest.Wait()
				require.Len(t, admitted, 1)
				require.Same(t, newHead, <-admitted)
				require.Len(t, done, 1)
				require.NoError(t, <-done)

				for range tc.next {
					release <- struct{}{}
				}
				synctest.Wait()
				for range tc.next {
					require.NoError(t, <-done)
				}
				require.Same(t, newHead, c.Get())
			})
		})
	}
}

func (s *WeightedSuite) TestReplaceWaitsForAdmittedWithAndPrecedesQueuedWith() {
	synctest.Test(s.T(), func(t *testing.T) {
		ctx := context.Background()
		oldHead := &testHead{c: 1}
		newHead := &testHead{c: 1}
		c := container.NewWeighted(oldHead, 1)
		release := make(chan struct{})
		defer close(release)
		admitted := make(chan *testHead, 1)
		finished := make(chan error, 1)
		go func() {
			finished <- c.With(ctx, func(h *testHead) error {
				admitted <- h
				<-release
				return nil
			})
		}()
		synctest.Wait()
		require.Same(t, oldHead, <-admitted)

		queued := make(chan *testHead, 1)
		queuedDone := make(chan error, 1)
		go func() {
			queuedDone <- c.With(ctx, func(h *testHead) error {
				queued <- h
				return nil
			})
		}()
		synctest.Wait()
		require.Empty(t, queued)

		replaced := make(chan error, 1)
		go func() { replaced <- c.ReplaceWith(ctx, newHead, commitReplacement) }()
		synctest.Wait()
		require.Empty(t, replaced)
		require.Empty(t, queued)
		require.Same(t, oldHead, c.Get())

		release <- struct{}{}
		synctest.Wait()
		require.NoError(t, <-finished)
		require.NoError(t, <-replaced)
		require.NoError(t, <-queuedDone)
		require.Same(t, newHead, <-queued)
		require.Same(t, newHead, c.Get())
	})
}
