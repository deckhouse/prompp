package container_test

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/util/locker"
)

type WeightedSuite struct {
	suite.Suite
}

func TestWeightedSuite(t *testing.T) {
	suite.Run(t, new(WeightedSuite))
}

func (s *WeightedSuite) TestGet() {
	expectedHead := &testHead{c: 2}
	c := container.NewWeighted(expectedHead, container.DefaultBackPressure)

	actualHead := c.Get()

	s.Equal(expectedHead, actualHead)
}

func (s *WeightedSuite) TestReplace() {
	// Arrange
	baseCtx := context.Background()
	expectedHead := &testHead{c: 2}
	newHead := &testHead{c: 3}
	c := container.NewWeighted(expectedHead, 0)

	// Act
	err := c.ReplaceWith(baseCtx, newHead, nil)

	// Assert
	s.Require().NoError(err)
	s.Same(newHead, c.Get())
}

func (s *WeightedSuite) TestReplaceCanceledBeforeCommit() {
	// Arrange
	expectedHead := &testHead{c: 2}
	newHead := &testHead{c: 3}
	c := container.NewWeighted(expectedHead, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	var committed bool
	err := c.ReplaceWith(ctx, newHead, func() { committed = true })

	// Assert
	s.ErrorIs(err, context.Canceled)
	s.False(committed)
	s.Same(expectedHead, c.Get())
}

func (s *WeightedSuite) TestWith() {
	baseCtx := context.Background()
	expectedHead := &testHead{c: 2}
	c := container.NewWeighted(expectedHead, container.DefaultBackPressure)

	err := c.With(baseCtx, func(h *testHead) error {
		if expectedHead.c != h.c {
			return fmt.Errorf("expectedHead(%d) not equal actual(%d)", expectedHead.c, h.c)
		}

		return nil
	})

	s.NoError(err)
}

func (s *WeightedSuite) TestWithError() {
	baseCtx := context.Background()
	expectedHead := &testHead{c: 1}
	c := container.NewWeighted(expectedHead, 1)

	synctest.Test(s.T(), func(*testing.T) {
		ctx, cancel := context.WithCancel(baseCtx)

		blockForever := make(chan struct{})
		defer close(blockForever)

		go c.With(baseCtx, func(_ *testHead) error {
			<-blockForever
			return nil
		})
		synctest.Wait()

		var err error
		go func() {
			err = c.With(ctx, func(_ *testHead) error {
				return nil
			})
		}()
		synctest.Wait()

		cancel()
		synctest.Wait()

		s.Require().Error(err)
		s.Require().ErrorIs(err, context.Canceled)
	})
}

func (s *WeightedSuite) TestClose() {
	baseCtx := context.Background()
	expectedHead := &testHead{c: 2}
	c := container.NewWeighted(expectedHead, container.DefaultBackPressure)

	err := c.Close()
	s.Require().NoError(err)

	actualHead := c.Get()
	s.Require().NotNil(actualHead)
	s.Equal(expectedHead.c, actualHead.c)

	var committed bool
	err = c.ReplaceWith(baseCtx, &testHead{c: 3}, func() { committed = true })
	s.Require().ErrorIs(err, locker.ErrSemaphoreClosed)
	s.False(committed)

	err = c.With(baseCtx, func(h *testHead) error {
		if expectedHead.c != h.c {
			return fmt.Errorf("expectedHead(%d) not equal actual(%d)", expectedHead.c, h.c)
		}

		return nil
	})
	s.Require().ErrorIs(err, locker.ErrSemaphoreClosed)
}

//
// testHead
//

// testHead implementation [container.Head].
type testHead struct {
	c int64
}

// Concurrency implementation [container.Head].
func (h *testHead) Concurrency() int64 {
	return h.c
}
