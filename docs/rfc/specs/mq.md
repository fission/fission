# Queue subscription and delivery

## Direct delivery

Kafka accepts HTTP 200 from the function.
Statestore accepts any 2xx response.
Both clients return redirects to the consumer as failed attempts.
Each retry posts to the original function URL.
After the last attempt, the normal error topic or drop policy applies.
Functions that previously relied on a redirect must return the result directly.

The [delivery model](mqdirect.tla) checks one event with one retry and a working error topic.
Each attempt can return 200, 204, 302, 307 or 500.
The model checks that no attempt visits a redirect destination and only an accepted status can produce success.
It assumes each HTTP attempt terminates.
`TestKafkaDirectDelivery` checks signed retries after a 307.
`TestStatestoreDirectDelivery` checks the error event after a 302.

## Response topics

Kafka and statestore read at most 1 MiB plus one byte for a configured response topic.
The extra byte detects overflow even when the function streams a response without a content length.
Only a complete body of at most 1 MiB qualifies for publication.
This limit also applies to custom Kafka producers.
Kafka can reject smaller bodies because record metadata counts toward the producer limit.

Kafka [retries the failed step in the same partition](#kafka-partition-retries).
An incomplete response requires another invocation.
A persistent oversized reply can block the partition until the function returns a smaller body.
Statestore logs and counts the failure and advances the cursor without retrying a successful invocation.

The [response model](mqreply.tla) uses a two-byte limit and assumes the read and publish operations return.
It checks complete replies, bounded reads, offset marking and termination.
The Go tests `TestReadTopicResponse`, `TestResponseTopicIntegrity` and `TestIncompleteKafkaReply` exercise the production limit.

## Kafka first record

A fresh group starts at the end of each partition.
Until Kafka stores a numeric offset, restarting can skip every record that arrived since the previous session started.
[Subscription setup](#kafka-startup) now persists the starting position before opening claims.
The following fallback covers a claim that still reports `OffsetNewest` (−1), for example after Sarama resets an out-of-range offset.
The high-water mark can already include later arrivals.
The handler reports zero initial lag for this sentinel and measures lag from the first record when it arrives.

Before invoking the function, the handler marks that first record’s own offset as the next one to read.
A successful session commit then preserves the record if its required output fails.
Only settlement advances the mark past the record.
The [first record model](kafkafirst.tla) covers a failed or successful first delivery with concurrent arrivals and a successful commit on release.
It excludes retention, a crash or failed commit before the first offset is durable, and a rebalance before receiving the first record.
In those cases Kafka can still start at the new end of the partition.
`TestKafkaFirstOffset` checks the mark before invocation and the behavior of later offsets.

## Kafka partition retries

When a required output fails, the consumer holds the current record.
Returning from the claim would end the Sarama session and cancel other partitions.
An incomplete reply requires another invocation.
For a complete response or error message, the consumer retries only the Kafka send.
It retains one pending output per blocked claim until Kafka acknowledges the send or the session ends.
An ambiguous acknowledgment can still produce duplicate messages.
A rebalance can replay the invocation.

The retry delay starts at 500 ms and doubles to a base of 30 seconds.
Jitter adds up to 20 percent.
Session cancellation interrupts the wait.
`MaxRetries` still controls ordinary function failures before error topic handling.
A permanent output failure can block that partition indefinitely.
Operators must restore the output topic or correct the reply size.
A retained message that exceeds the producer limit can require a restart after correcting the function.

The [retry model](kafkaretry.tla) checks that one partition can make progress while the other repeatedly fails.
It assumes fair scheduling of the healthy invocation, returning broker calls and no external rebalance.
`TestKafkaLiveFirstReply` holds an invocation open on another partition during a short read.
`TestDeliveryPrefix` checks that failed sends reuse the output and preserve ordering.
`TestKafkaRetryBackoff` checks the delay range with simulated time.

## Kafka offset marking

`kafkaack` models two ordered records in one partition.
A successful invocation settles a record once its configured response topic acknowledges the output.
An exhausted invocation settles after publishing to the error topic, or after the existing terminal drop when no error topic is configured.
The model stops progress at a failed record because a later mark would also cover that record.
Its restart represents a new attempt, including a retry within the same claim.
`TestDeliveryPrefix` exercises both output topics.

`Prefix` checks that every marked offset covers only settled records.
`SafeClose` and `NoLateMark` cover channel closure and cancellation observed before marking.
The final context check and mark form one model step.
Sarama can cancel between them in Go.
The model permits replay after a lost commit and does not guarantee exactly-once invocation.

## Kafka startup

A new subscription skips historical records.
During `Setup`, the handler fetches committed offsets for the assigned partitions in one request.
It preserves existing positions, including offset zero.
For each missing position, it queries the partition end and marks that numeric offset.
Sarama's `Commit` returns no error, so the handler reads the offsets back from Kafka.
A missing, different or unreadable starting offset fails setup before any claim starts.
A later setup can resume a partially committed assignment.
The extra requests occur at assignment time only.

The [startup model](kafkastart.tla) explores two partitions, partial commits and a crash immediately after readiness.
A record arrives on each partition while the consumer is offline.
`NoSkip` checks that the next session starts at the original position, including any existing backlog.
The model assumes one owner per partition, accurate broker reads and retained data and offsets.
It excludes outside offset changes, log truncation and records published before the partition end was sampled.
`TestKafkaLiveLifecycle` checks the committed positions at readiness and delivers offline records after a restart.
`TestKafkaPinStartingOffsets` checks partial and failed commits.

`kafkaready` models a new consumer group with two assigned partitions and no committed offsets.
It models the readiness barrier independently of the commit protocol, with each partition selecting its starting offset when it opens.
The publisher sends one record per partition after `Subscribe` returns.
`NoSkip` checks that neither record falls before its starting offset.
`AllReady` checks that readiness coincides with the last partition opening.
The `setup` and `first` cases show how signaling in `Setup` or on the first claim can lose a record.

The handler counts assigned partitions in `Setup` and signals when all have entered `ConsumeClaim`.
An idle member is ready immediately.
If a partition stays unreadable, the caller can cancel startup after one group rebalance timeout.
`CanAbort` checks that cancellation is available after expiry even if no further claim opens.
The `unbounded` case omits that option.
The model assumes that cancellation and client cleanup finish.
It does not bound broker calls or the time to close clients.
This model covers the initial assignment of one member.
It excludes delivery failures, rebalances and offset commits.

To test startup, group changes, cancellation, first-record replay and both output topics, set `FISSION_KAFKA_TEST_BROKER` to a disposable broker that allows topic creation and deletion.
Run `go test -race -tags=integration -count=1 -run 'TestKafkaLive(FirstReply|Lifecycle)$' ./pkg/mqtrigger/messageQueue/kafka`.

## KEDA recovery

`kedarepair` starts after a successful reconcile of a trigger with authentication.
One child can disappear without a trigger edit.
The controller requests a check after five minutes and uses the workqueue retry path on API errors.
Healthy checks verify ownership and deletion state without reading Secret data.
They do not compare resource contents or repair arbitrary changes to the child spec.

The model allows one transient failure and assumes weak fairness for scheduled checks.
`Recovery` requires eventual repair or tenant removal.
`Quiescence` requires scheduled work to stop after tenant removal.
`InScope` checks membership at request start.
Removal during an in-flight API call is outside the model.
The `watch`, `retry` and `scope` cases omit scheduling, error retries and membership checks respectively.
Set `Fault` to `"cache"` in a copy of the positive configuration to reproduce the temporal failure when checks trust the cached trigger alone.

## KEDA child resources

`kedachild` models one Deployment, ScaledObject or TriggerAuthentication name.
A prior trigger can still own the resource while garbage collection is pending.
`CurrentOwner` rules out accepting that resource as a successful reconcile.
`SafeDelete` checks that cleanup preserves a foreign child even if ownership changes after the read.
The `exists`, `owner` and `revision` cases omit the create collision check, owner check and delete preconditions respectively.

The model treats a create conflict as a retry and combines UID and resource version into one identity.
It checks one child at a time.
It does not assume that all three resources change atomically or that garbage collection will finish.

## MQ consumer identity

`mqconsumer` models one classic trigger and one spec change or same-name replacement.
A delayed retry can arrive before or after that event.
A consumer can stop while a reconcile waits in the queue.
When the queue drains, `Current` checks the UID and generation and `Running` checks that the consumer is live.
`Stable` forbids stopping a matching live consumer on a retry.

The `filter` case drops a replacement event and `uid` reuses the previous object's consumer.
The `restart` case interrupts a live consumer and `dead` reuses a stopped consumer.
The model assumes a successful synchronous subscribe and one worker per key.
It does not detect a consumer that stops without a subsequent reconcile.

## MQ shutdown

`mqshutdown` models one consumer, two Kafka clients and one registration request.
Cancellation can precede setup, interrupt registration or follow a successful reply.
`NoStrandedReply` requires the manager to answer an accepted request before stopping.
`NoLostWakeup` checks that a cancelled startup can still return without a ready signal.
`Released` requires both clients of a registered consumer to close before the manager returns.
Each failing configuration removes one of these protections.

The model assumes that the Kafka library returns from consumption and client cleanup.
It does not bound network time or prove scheduling fairness.
The Go tests also cover concurrent stops, repeated session setup and a late subscription result.

## Subscription status during provider handoff

`mqstatus` models a delayed result and one change to a trigger.
A replacement has a new UID and the same generation.
A provider change retains the UID and advances the generation.
The model tracks only conditions for the current generation.
It treats a guarded status update as atomic and omits persistent API failures.

`Current` rejects an old result applied to a replacement or newer specification.
`OwnerWins` protects a subscription result from a late release by the previous provider.
The failing configurations omit one guard each.
`TestTriggerStatusConflict` exercises the resource version conflict and retry paths with a fake client.

## Topic cursor ownership

`cursoridentity` models two identities with the same trigger name and different stream heads.
Both can attempt to claim a legacy cursor before either creates a scoped record.
Zero denotes a missing record in this model.
The legacy sequence is positive and either below both heads or above both heads.

`OneOwner` limits migration to one identity.
`NoSkip` prevents a starting position beyond the stream head.
`Independent` checks that other identities start at their own heads.
`Backlog` preserves a valid legacy position.
The failing configurations share a key, reuse the legacy position, or accept an impossible position.
The model covers initialization with fixed heads.
`TestCursorIdentity` also checks late writes from a previous subscriber.

## Topic cursor recovery

`cursorretry` starts after terminal delivery of one event.
The first cursor write fails or its response is lost.
A second consumer can advance the cursor before an idle poll.
The poll assumes that the store is available again and that a conflict reload succeeds.

`Recovered` requires the consumer to confirm durable progress after that poll.
`SafeTrim` keeps the retention floor at or below the durable cursor.
`Monotonic` protects a newer commit from the other consumer.
The failing configurations skip the retry, assume the failed write succeeded, or overwrite a newer cursor.
`TestIdleCursorRecovery` also checks delivery after a restart.

## Expected failures

- `kafkaack-ack.cfg` marks a failed output and violates `Prefix`.
- `kafkaack-skip.cfg` marks past an earlier failed output and violates `Prefix`.
- `kafkaack-cancel.cfg` ignores observed cancellation and violates `NoLateMark`.
- `kafkaack-closed.cfg` dereferences a closed channel result and violates `SafeClose`.
