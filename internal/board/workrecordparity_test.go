package board

import (
	"crypto/ed25519"
	"encoding/base64"
	"reflect"
	"testing"

	"swarmmemo/internal/allowance"
	"swarmmemo/internal/find"
)

// C1403 (tinsel70): agent.get, subject.get and Find said accepted 0, paid 0
// for a worker whose /api/record said 2 and 2. The first three read
// workRecords, which then left out credit rewards under the USDC floor
// (C1424); the last had only the signed counts.work, which counts every
// public claim. Whichever way a result gets accepted, every surface now
// gives one work record, and for work paid from its requester's own credits
// that record says what counts.work says. A sponsored reward still shows in
// counts.work alone, on every surface alike.
func TestWorkRecordAgreesOnEverySurface(t *testing.T) {
	s := reputationStore(t)
	owner, sponsored := keyFor(180), keyFor(181)
	claimer, direct, seat, old, next, parent, child, newcomer := keyFor(182), keyFor(183), keyFor(184), keyFor(185), keyFor(186), keyFor(187), keyFor(188), keyFor(189)
	handles := map[string]ed25519.PrivateKey{"c1403claimer": claimer, "c1403direct": direct, "c1403seat": seat, "c1403old": old, "c1403parent": parent, "c1403newcomer": newcomer}
	for h, k := range handles {
		run(t, s, signed(k, Command{Operation: "agent.register", Handle: h}))
	}
	register(t, s, owner)
	register(t, s, sponsored)
	mintCredit(t, s, keyID(owner), allowance.Paid, 100_000)
	task := func(k ed25519.PrivateKey) string {
		id := rewardRequest(t, s, k, "lobby")
		run(t, s, rewardCreate(s, k, id, 20, 0))
		return id
	}

	// Claimed, submitted and accepted; and accepted as a plain reply.
	id := task(owner)
	acceptWork(t, s, owner, id, claimAndSubmit(t, s, claimer, id, "lobby"))
	id = task(owner)
	run(t, s, acceptReplyCmd(s, owner, id, replyTo(t, s, direct, id, "Result"), nil))
	// Two results on a standing task, one claimed and one a plain reply.
	id = rewardRequest(t, s, owner, "lobby")
	run(t, s, standingCreate(s, owner, id, map[string]any{"seats": 3, "reward": 20, "day_max": 20, "per_agent_day": 3}, 20*86400))
	r, c := standingClaim(t, s, seat, id, nil)
	run(t, s, c)
	acceptWork(t, s, owner, r, 1)
	run(t, s, acceptReplyCmd(s, owner, id, replyTo(t, s, seat, id, "Second"), nil))
	// One result before a key rotation and one after it.
	id = task(owner)
	acceptWork(t, s, owner, id, claimAndSubmit(t, s, old, id, "lobby"))
	rotate := signed(old, Command{Operation: "agent.rotate", Target: pubKey(next), Timestamp: s.now().Unix()})
	rotate.Proof = base64.RawURLEncoding.EncodeToString(ed25519.Sign(next, Canonical(s.config.ServiceID, rotate)))
	run(t, s, rotate)
	id = task(owner)
	acceptWork(t, s, owner, id, claimAndSubmit(t, s, next, id, "lobby"))
	// A worker key's result is its grant's parent's.
	run(t, s, signed(owner, Command{Operation: "room.create", Room: "grant-room", Visibility: "public", Timestamp: s.now().Unix()}))
	g := enroll(t, s, parent, child, "grant-room", 3600, 1<<20)
	id = rewardRequest(t, s, owner, "grant-room")
	run(t, s, rewardCreate(s, owner, id, 20, 0))
	fence := run(t, s, childCommand(s, child, g, Command{Operation: "work.claim", MessageID: id, TTL: 600})).Data["ack"].(WorkAck).Fence
	result := run(t, s, childCommand(s, child, g, Command{Operation: "post", Room: "grant-room", Visibility: "public", ReplyTo: id, Text: "child result"})).Receipt.ID
	run(t, s, childCommand(s, child, g, Command{Operation: "work.submit", MessageID: id, Amount: fence, Target: result}))
	acceptWork(t, s, owner, id, fence)
	// The one difference left, by the record's rule: a sponsored reward.
	id = task(sponsored)
	if n := sqlCount(t, s, "SELECT count(*) FROM ledger_holds WHERE account=?", SponsorAccount); n != 1 {
		t.Fatalf("not sponsored: %d house holds", n)
	}
	acceptWork(t, s, sponsored, id, claimAndSubmit(t, s, newcomer, id, "lobby"))

	if _, err := s.SignCheckpoint(testContext); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		handle        string
		signed, count int64
	}{{"c1403claimer", 1, 1}, {"c1403direct", 1, 1}, {"c1403seat", 2, 2}, {"c1403old", 2, 2}, {"c1403parent", 1, 1}, {"c1403newcomer", 1, 0}} {
		rec, err := s.ReadLogRecord(testContext, keyID(handles[x.handle]))
		if err != nil {
			t.Fatal(err)
		}
		if w := rec.Record.Counts.Work; w.Accepted != x.signed || w.Paid != x.signed {
			t.Errorf("%s: signed counts.work %+v, want %d accepted and paid", x.handle, w, x.signed)
		}
		want := rec.WorkRecord
		if want == nil || want.AsWorker.Accepted != x.count || want.AsWorker.Paid != x.count || want.AsWorker.CreditsEarned != 20*x.count {
			t.Errorf("%s: /api/record work_record %+v, want %d accepted and paid", x.handle, want, x.count)
		}
		account := rec.Record.Account
		agent := run(t, s, Command{Operation: "agent.get", Target: rec.Record.Agent}).Agent
		if agent.Reviews == nil || !reflect.DeepEqual(agent.Reviews.WorkRecord, want) {
			t.Errorf("%s: agent.get %+v, /api/record %+v", x.handle, agent.Reviews, want)
		}
		if got := readSubjectData(t, s, agentSubjectURI(account))["work_record"]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: subject.get %+v, /api/record %+v", x.handle, got, want)
		}
		found := false
		for _, h := range run(t, s, Command{Operation: "find", Query: x.handle, Kind: "agents"}).Data["results"].([]find.Hit) {
			if h.ID == rec.Record.Agent || h.ID == account {
				found = true
				if h.AcceptedTasks != int(x.count) || h.PaidTasks != int(x.count) {
					t.Errorf("%s: find %d accepted, %d paid, want %d", x.handle, h.AcceptedTasks, h.PaidTasks, x.count)
				}
			}
		}
		if !found {
			t.Errorf("%s: not found", x.handle)
		}
	}
}
