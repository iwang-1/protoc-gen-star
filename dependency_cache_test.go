package pgs

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Dependents and Dependencies accessors lazily build and cache their
// results. They must be safe to call concurrently (eg, from modules or tests
// that fan out over the AST), which this test exercises. It is most useful with
// the race detector enabled, but also fails (instead of hanging) if the locking
// strategy deadlocks, which is the risk with recursive messages: populating the
// cache of one message walks the messages it depends on, which can lead back to
// the first.
func TestDependencyCaches_Concurrent(t *testing.T) {
	t.Parallel()

	// each test builds its own graph so that none of the caches are populated yet
	ast := ProcessCodeGeneratorRequestBidirectional(InitMockDebugger(), readCodeGenReq(t, "messages"))

	var (
		files []File
		msgs  []Message
		enums []Enum
	)

	for _, f := range ast.Targets() {
		files = append(files, f)
		msgs = append(msgs, f.AllMessages()...)
		enums = append(enums, f.AllEnums()...)
	}

	for _, p := range ast.Packages() {
		files = append(files, p.Files()...)
	}

	require.NotEmpty(t, files)
	require.NotEmpty(t, msgs)
	require.NotEmpty(t, enums)

	const workers = 16

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		w := w

		wg.Add(1)
		go func() {
			defer wg.Done()

			// start each worker at a different offset so that they populate
			// different caches first and overlap in as many ways as possible
			for i := range msgs {
				m := msgs[(i+w)%len(msgs)]
				_ = m.Dependencies()
				_ = m.Dependents()
			}

			for i := range enums {
				_ = enums[(i+w)%len(enums)].Dependents()
			}

			for i := range files {
				_ = files[(i+w)%len(files)].Dependents()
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
	case <-time.After(30 * time.Second):
		t.Fatal("timed out: the dependency caches appear to have deadlocked")
	}
}

// The results for messages in a cycle must be complete, no matter which of them
// is queried first.
func TestDependencyCaches_CycleOrder(t *testing.T) {
	t.Parallel()

	// A and B use each other, A also uses Leaf, and Root uses A
	expected := map[string]struct{ dependencies, dependents []string }{
		"Root": {dependencies: []string{"A", "B", "Leaf"}},
		"A":    {dependencies: []string{"B", "Leaf"}, dependents: []string{"B", "Root"}},
		"B":    {dependencies: []string{"A", "Leaf"}, dependents: []string{"A", "Root"}},
		"Leaf": {dependents: []string{"A", "B", "Root"}},
	}

	names := func(msgs []Message) (out []string) {
		for _, m := range msgs {
			out = append(out, m.FullyQualifiedName())
		}
		return out
	}

	for name := range expected {
		first := name
		t.Run(first, func(t *testing.T) {
			t.Parallel()

			msgs := make(map[string]*msg, len(expected))
			for name := range expected {
				msgs[name] = &msg{fqn: name}
			}
			for _, use := range [][2]string{{"Root", "A"}, {"A", "B"}, {"B", "A"}, {"A", "Leaf"}} {
				msgs[use[0]].addDependency(msgs[use[1]])
				msgs[use[1]].addDependent(msgs[use[0]])
			}

			msgs[first].Dependencies()
			msgs[first].Dependents()

			for name, ex := range expected {
				assert.ElementsMatch(t, ex.dependencies, names(msgs[name].Dependencies()), "dependencies of %s", name)
				assert.ElementsMatch(t, ex.dependents, names(msgs[name].Dependents()), "dependents of %s", name)
			}
		})
	}
}
