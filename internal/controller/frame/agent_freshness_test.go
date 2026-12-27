/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"testing"
	"time"

	"github.com/hearthrack/hearthrack/internal/storage"
)

// The agent writes an unchanged report only once it is AgentRepublishAfter
// old, so observedAt ages up to that plus the tick it waits for, plus that
// tick's lateness. Every reader that treats an old observedAt as "the agent
// is silent" or "refuse to destroy" must leave room for it, or a healthy
// node would read as silent and a claim would be refused for no reason.
func TestAgentHeartbeatStaysInsideEveryFreshnessWindow(t *testing.T) {
	const tick = 30 * time.Second // cmd/agent observeInterval
	worst := storage.AgentRepublishAfter + 2*tick
	for name, window := range map[string]time.Duration{
		"observationMaxAge (disk claim, OSD replacement)":   observationMaxAge,
		"storage.AgentSilentAfter":                          storage.AgentSilentAfter,
		"zfsScrubFreshRead":                                 zfsScrubFreshRead,
		"console agentFreshness, src/lib/disk-inventory.ts": 120 * time.Second,
	} {
		if worst >= window {
			t.Errorf("%s is %s: an unchanged report can be %s old", name, window, worst)
		}
	}
}
