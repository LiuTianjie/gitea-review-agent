package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/turning4th/codex-gitea/internal/model"
)

type finishSkipStore struct {
	model.Store
	logs []string
}

func (s *finishSkipStore) AppendJobLog(_ context.Context, _ int64, stage, message string) error {
	s.logs = append(s.logs, stage+": "+message)
	return nil
}

func (s *finishSkipStore) FinishRunningJobDetailed(context.Context, int64, model.JobFinish) (bool, error) {
	return false, nil
}

type nilProcessor struct{}

type concurrentStore struct{ model.Store }

func (concurrentStore) AppendJobLog(context.Context, int64, string, string) error { return nil }
func (concurrentStore) FinishRunningJobDetailed(context.Context, int64, model.JobFinish) (bool, error) {
	return true, nil
}

type blockingProcessor struct{ started, stopped chan int64 }

func (p blockingProcessor) Process(ctx context.Context, job *model.Job) error {
	p.started <- job.ID
	<-ctx.Done()
	p.stopped <- job.ID
	return ctx.Err()
}

func TestDifferentPullsRunIndependentlyAndCancelOnlyTarget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := blockingProcessor{make(chan int64, 2), make(chan int64, 2)}
	q := New(concurrentStore{}, p, 2, nil)
	first := model.PRRef{Owner: "acme", Repo: "widgets", Number: 7}
	second := first
	second.Number = 8
	done := make(chan struct{}, 2)
	for i, pr := range []model.PRRef{first, second} {
		go func(id int64, pr model.PRRef) { q.run(ctx, &model.Job{ID: id, PR: pr}); done <- struct{}{} }(int64(i+1), pr)
	}
	t.Cleanup(func() {
		cancel()
		for range 2 {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("worker did not exit")
			}
		}
	})
	for range 2 {
		select {
		case <-p.started:
		case <-time.After(2 * time.Second):
			t.Fatal("different PRs in the same repository were serialized")
		}
	}
	q.CancelInFlight(first)
	select {
	case id := <-p.stopped:
		if id != 1 {
			t.Fatalf("canceled job %d, want 1", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("target was not canceled")
	}
	q.CancelInFlight(second)
	select {
	case id := <-p.stopped:
		if id != 2 {
			t.Fatalf("canceled job %d, want 2", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second job was not canceled")
	}
}

func (nilProcessor) Process(context.Context, *model.Job) error { return nil }

func TestRunSkipsFinishWhenJobNoLongerRunning(t *testing.T) {
	st := &finishSkipStore{}
	q := New(st, nilProcessor{}, 1, nil)
	q.run(context.Background(), &model.Job{
		ID: 1,
		PR: model.PRRef{Owner: "acme", Repo: "widgets", Number: 7},
	})

	for _, line := range st.logs {
		if strings.Contains(line, "finish skipped because job is no longer running") {
			return
		}
	}
	t.Fatalf("finish skip log not found in %v", st.logs)
}
