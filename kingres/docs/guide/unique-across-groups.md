<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# A value that must be unique across all shard groups

This page is for a team that distributes a table by one column (for example `customer_id`) and still needs another column (for example the `ref` that a payment processor assigns) to be unique over the whole table. It came from issue 116. It describes a pattern that works with the features of release 0.5.5 and later; it is a way to model the data, not a new constraint. A real cross-group unique constraint does not exist in KingresDB (see "What this is not").

## Why `UNIQUE (ref)` is refused

A distributed table is split into buckets by the hash of its distribution column. A unique index belongs to one bucket, so PostgreSQL can only check uniqueness inside it. A unique constraint that does not contain the distribution column cannot be kept, and the distribute request is refused with the blocker `unique_without_distribution_column` (REST `422`, the extension reports it in the preview). Replacing it with `UNIQUE (customer_id, ref)` is accepted, but then two customers can both have `p-42`.

## The pattern: a reservation table distributed by the unique value

Keep a second, small table whose distribution column **is** the value that must be unique. Its primary key on that column is a real unique constraint, because all rows with the same `ref` hash to the same bucket. Write the reservation and the payment in **one transaction**.

```sql
CREATE TABLE payments (
  customer_id int    NOT NULL,
  payment_id  bigint NOT NULL,
  ref         text   NOT NULL,
  amount      bigint,
  PRIMARY KEY (customer_id, payment_id)
);
CREATE TABLE payment_ref (
  ref         text PRIMARY KEY,          -- the unique value, and the distribution column
  customer_id int    NOT NULL,
  payment_id  bigint NOT NULL,
  amount      bigint
);
-- distribute them (console, kingres-cli table distribute, or PUT .../distribution):
--   payments    by customer_id
--   payment_ref by ref
```

The write, from any node:

```sql
BEGIN;
INSERT INTO payment_ref (ref, customer_id, payment_id, amount) VALUES ('p-42', 10, 1001, 500);
INSERT INTO payments    (customer_id, payment_id, ref, amount) VALUES (10, 1001, 'p-42', 500);
COMMIT;
```

Do the reservation first: a duplicate then ends the transaction before any other work is done. The two rows are usually on different shard groups; the commit is then a two-phase commit across them.

### As a function

The same steps, with the answer to a retry built in, as one function (create it on **every** node: functions are not copied by KingresDB):

```sql
CREATE OR REPLACE FUNCTION record_payment(p_customer int, p_payment bigint, p_ref text, p_amount bigint)
RETURNS text LANGUAGE plpgsql AS $$
DECLARE r payment_ref%ROWTYPE;
BEGIN
  INSERT INTO payment_ref (ref, customer_id, payment_id, amount)
  VALUES (p_ref, p_customer, p_payment, p_amount)
  ON CONFLICT (ref) DO NOTHING;
  IF NOT FOUND THEN
    SELECT * INTO r FROM payment_ref WHERE ref = p_ref;
    IF r.customer_id = p_customer AND r.payment_id = p_payment AND r.amount = p_amount THEN
      RETURN 'already recorded';          -- the same request again (a retry)
    END IF;
    RAISE EXCEPTION 'reference % belongs to another payment', p_ref
      USING ERRCODE = 'unique_violation';  -- 23505, as a plain unique constraint would
  END IF;
  INSERT INTO payments (customer_id, payment_id, ref, amount)
  VALUES (p_customer, p_payment, p_ref, p_amount);
  RETURN 'recorded';
END $$;

SELECT record_payment(10, 1001, 'p-42', 500);   -- recorded
SELECT record_payment(10, 1001, 'p-42', 500);   -- already recorded
SELECT record_payment(11, 2001, 'p-42', 500);   -- ERROR 23505: reference p-42 belongs to another payment
```

## What KingresDB guarantees here, and what each case does

The guarantees below come from the two-phase commit of `kingres_shard` ([the extension README](../../../contrib/kingres_shard/README.md), "Guarantees" and "High availability") and were run on a cluster of three servers (release 0.5.5, PostgreSQL 18, three shard groups, 12 buckets, a synchronous standby per server, `READ COMMITTED`).

- **Atomic across groups.** A transaction that writes on two or more groups prepares every part, writes its decision, then commits the parts. The reservation and the payment both commit or neither does. Run: after every case below, a join found no reservation without a payment and no payment without a reservation, and no prepared transaction was left.
- **Not a global snapshot.** Each group commits at its own moment, so a reader can see the reservation a moment before the payment ([limitations.md](limitations.md), "No global snapshot"). Reading in the retry path (below) must allow for it.
- **`SERIALIZABLE` and `REPEATABLE READ` were not tried.** Everything here was run in `READ COMMITTED`. `SERIALIZABLE` does not detect conflicts across groups ([limitations.md](limitations.md)); the cases below are claimed for `READ COMMITTED` only.

| Case | What happens (as run) |
|---|---|
| Two transactions with the same `ref` at the same time, from two nodes, customers on different groups | The second one **waits** at its `INSERT INTO payment_ref` for the first to finish. When the first commits, the second fails at that statement with SQLSTATE **`23505`** (`duplicate key value violates unique constraint "payment_ref_bNNNN_pkey"`, with the key in the `DETAIL`). In the run it waited about 4 s, the time the first held its transaction open. At most one commits. The error is a plain `23505` from the reservation's primary key, not from `COMMIT`; the rest of the transaction is aborted (`25P02` until `ROLLBACK`). |
| Three sessions on three nodes, same `ref`, started together | Exactly one commits; the other two get `23505` (or, in the function, its own `23505`). |
| The first transaction rolls back | The waiting one is released and its `INSERT` succeeds; its payment commits. A rolled-back transaction leaves no reservation: the reservation is part of the same transaction. |
| A retry of a request that did commit (for example the answer was lost) | The reservation `INSERT` fails with `23505`. Look the reservation up: if `customer_id`, `payment_id` and `amount` equal the request, it is the same payment. The function above does this. |
| Changing a reference | `UPDATE payment_ref SET ref = ...` is refused (`0A000`: an update of the distribution column is not supported). In one transaction: `INSERT` the new reservation, `UPDATE payments SET ref = new`, `DELETE` the old reservation. Run: it works, and a new value that exists fails with `23505`. |
| Deleting a payment | Delete the reservation in the same transaction, or the reference stays taken. |
| Putting the constraint on data that exists | Find duplicates first: `SELECT ref, count(*), array_agg(customer_id) FROM payments GROUP BY ref HAVING count(*) > 1`. Then `INSERT INTO payment_ref SELECT ref, customer_id, payment_id, amount FROM payments` in one transaction: with a duplicate it fails with `23505` and names the key (run), and nothing is kept. |
| Buckets of the reservation table move while writers run | Run: two sessions on two nodes wrote 300 payments each, and each tried 75 times to reuse a reference that existed, while eight buckets of `payment_ref` were moved between groups (`kingres.move_bucket`, a superuser call, one after the other). Result: all 150 attempts at a duplicate got `23505`, no other error was seen, 600 reservations and 600 payments, no duplicate reference, no orphan on either side, no prepared transaction left. A writer that meets the switch of a bucket can still get `KS001`; repeat the whole transaction. |

An audit query that must return no rows (run it from time to time, it reads both tables):

```sql
SELECT r.ref FROM payment_ref r
  LEFT JOIN payments p ON p.customer_id = r.customer_id AND p.payment_id = r.payment_id
 WHERE p.payment_id IS NULL;                      -- a reservation without a payment
SELECT p.ref FROM payments p
  LEFT JOIN payment_ref r ON r.ref = p.ref AND r.customer_id = p.customer_id AND r.payment_id = p.payment_id
 WHERE r.ref IS NULL;                             -- a payment that bypassed the reservation
```

Both can show a row for a moment while a transaction is committing on the two groups; ask again before you act on a row.

### The retry after a lost answer

If the client did not see the answer of a `COMMIT`, it does not know whether the payment exists. Repeat the **same** request (same `ref`, `customer_id`, `payment_id`, `amount`): `23505` on the reservation, or `already recorded` from the function, means it did. Compare the reservation with the request before you decide:

```sql
SELECT r.customer_id, r.payment_id, r.amount AS reserved, p.amount AS paid
  FROM payment_ref r
  LEFT JOIN payments p ON p.customer_id = r.customer_id AND p.payment_id = r.payment_id
 WHERE r.ref = 'p-42';
```

If the reservation is the same request, the payment is the one that was asked for. If `paid` is empty, the commit is finishing on the group of the customer (the reservation can be visible a moment before the payment, see above): read again after a short wait. If the reservation belongs to another customer or payment, the reference is really taken: report it and do not retry.

The loss of an answer was tested here by repeating the request after a commit, not by cutting a connection at the moment of the commit; the recovery of a commit that was cut half way is covered by the tests of the extension (`t/050`) and described below.

## Durability

- Every server needs `max_prepared_transactions` greater than zero. It was 100 on the cluster of the run.
- The origin of the transaction flushes its commit record before the second phase, whatever `synchronous_commit` says, and waits for its synchronous standby. A cluster made by the control plane has a standby per server (`synchronous_standby_names = ANY 1 (kingres_standby_1)` was set in the run). With a synchronous standby the outcome is the same on every node after a failover of any group: the reservation and the payment are both there or both gone. A participant that cannot confirm that its prepared part is durable makes the client's `COMMIT` fail with `KS005`, nothing committed: repeat the request.
- Without a synchronous standby (asynchronous, or the group runs without it), a failover can lose a committed part. The extension records it (`kingres.dtx_incident`, `check_cluster()`), but a payment without its reservation, or a reservation without its payment, is then possible. The audit query finds both. Run the groups of a payments table with their synchronous standbys.
- A participant that does not answer the second phase within `kingres_shard.node_timeout` (1 minute) leaves its part to the recovery worker. The client sees a warning and success; until recovery finishes, the part is prepared and its row holds a lock: a second transaction with the same `ref` waits.
- A failover during the transaction, or during a bucket move, was **not** run for this page (the owner has held failover trials). What is said about it comes from the extension README and its tests.

## What it costs

- **One more row per payment** (a reservation of the size of `ref` plus the ids), one more index on the group that owns the `ref`, and one write on a group that is usually another one than the customer's.
- **A two-phase commit for every payment** whose two rows are on two groups. The commit has to prepare on both groups and flush, so a payment takes about two to three times the latency of a payment that stays on one group. The run measured, on a loaded laptop (three containers, one session, 300 transactions in a loop, noisy: the repeats varied by a factor of five): the best of three runs was about 17 ms per single-row insert, about 16 ms per single-group transaction and about 43 ms per payment with a reservation. Treat these as an order of magnitude and measure your own hardware and your own mix; no benchmark of throughput under many writers was run.
- **A lock on the reference** until the transaction ends, so a second writer of the same `ref` waits as long as the first one takes to commit. Keep the transaction short: reserve and pay, nothing else, and do not wait for an external call inside it.
- A prepared transaction that is not finished (a node was down) holds its locks; the recovery worker finishes it (extension README, "High availability").

## What this is not

- **It is not enforced by the database.** Nothing ties `payments` to `payment_ref`: a foreign key between two distributed tables with different distribution columns is not available. A role that can write `payments` directly can bypass the reservation. Give the application one way in (the function, or one data access layer) and run the audit query. The run used the function as the invoking role; a `SECURITY DEFINER` function and a grant scheme that closes the direct inserts were not tried.
- **It does not make the unique value cheap to change.** A change is a delete and an insert in one transaction (above).
- **It is not a cross-group unique constraint.** A real constraint that the planner and the primary keys keep for you is a larger feature, not promised for any release; if you need it, say so on issue 116.
- The same shape serves other global rules (a unique e-mail per tenant table distributed by tenant, one open invoice per order, a mutex on an external id): one small table distributed by the value, written in the same transaction as the row it protects.

See also: [operator-guide.md](operator-guide.md) section 5 (distributing a table), [limitations.md](limitations.md) ("No global snapshot", "`SERIALIZABLE` does not detect write skew across shard groups"), and the extension README (two-phase commit, "High availability").
