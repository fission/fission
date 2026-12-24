# SQL storage under contention

## PostgreSQL writes without a TTL

`kvfast` checks that the guarded statement returns the same version or conflict as a locked write.
It models an absent row, an expired row, and a live version 1 with or without an expiry.
Zero denotes a conflict.
Another writer can replace the row before the first attempt or the fallback.
The model assumes a statement that changes zero rows leaves the key untouched.
It treats the fallback as atomic.

The failing configurations ignore expiry, ignore the expected version, or reuse a stale decision after a concurrent change.
`TestPostgres_KVRowWait` covers changes to the expiry during lock waits.
`BenchmarkPostgresKVWrite` compares overwrites, conditional updates, expiring writes and creates on a local test database.

## Key expiry during PostgreSQL writes

`kvrow` models a writer waiting on an existing row or a pending insert.
The first transaction can commit a version that expires at tick one or roll back.
Rollback restores a live value for an existing row and leaves an absent key for an insert.
The waiting writer can create, overwrite, update or delete.
`Live` and `Expired` check the resulting version or conflict.
`FreshTTL` checks the lifetime of a successful write.

The failing configurations sample time before the row or unique index wait.
The passing model treats locking and any retry after an insert conflict as one acquisition.
It assumes acquisition succeeds and does not bound commit latency.
`TestPostgres_KVRowWait` exercises actual row locks, insert conflicts and rollback.

## Key expiry during SQL connection waits

`kvwait` models one statement that runs before, at, or after the expiry of key a.
Key b remains live.
The caller acquires a connection and runs the statement in one step.
The model excludes row lock waits and commit latency.

The failing configurations sample the clock at request arrival.
They show an update or delete accepting an expired version, a rejected create, an expired list entry, a wrong overwrite version, and a shortened TTL.
The passing model checks expiry at connection acquisition.
`TestKVConnectionWait` covers all six cases with an exact clock boundary in SQLite.
`TestPostgres_KVWait` checks write, delete, and list on a single-connection pool.

## Queue visibility during SQL connection waits

`queuewait` models one operation, a one-tick delay and up to three ticks of waiting.
The lookup uses the time when a worker acquires the connection.
The lease deadline starts after the batch read.
The model treats writing the batch and committing as one step.
It does not bound commit or network latency.

`Visible` catches a worker that skips an item already due when it acquires the connection.
`FullWindow` checks the deadline against the time of the write.
Four failing configurations use the request arrival time for lookup, initial delay, lease expiry or retry delay.
The `row` configuration starts the retry delay after acquiring a connection but before locking the leased row.
A lock wait then consumes part of the delay and violates `FullWindow`.
`TestPostgres_QueueWait` checks the stored deadlines against the time just before the connection or row lock becomes available.
`TestQueueConnectionWait` holds the only SQLite connection and checks both sides of the deadline.

## Concurrent enqueue

Two writers use the same queue and deduplication key.
An insert can commit or abort.
A consumer can settle a message after commit.
`OneActive` permits at most one unsettled message.
`DurableID` requires each successful call to return an ID that committed.
Settlement permits reuse of the key.

The `race` configuration lets both writers miss the same lookup.
The `snapshot` configuration serializes writers but lets the second writer read a snapshot from before the first commit.
Both violate `OneActive`.
The passing model serializes the lookup and insert and reads a fresh snapshot after the lock.
