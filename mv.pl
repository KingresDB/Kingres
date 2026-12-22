use strict; use warnings;
my $f='src/bucket_move.c'; open my $h,'<:raw',$f or die; local $/; my $t=<$h>; close $h;
my $helper = <<'C';
/*
 * The gate of a participant (kingres_shard.serializable_across_groups = enforce, issue 99, ADR 0085): the cut-over of a bucket
 * move changes where rows live, so it is a cross-group transaction of the mode.  It takes the gate of the group exclusively,
 * without queueing, for at most budget_ms (a cross-group transaction on the group that is still running ends by itself or
 * the attempt gives up and the move backs off, like for any other lock), and counts itself in the epoch of the gate, so that
 * a cross-group transaction whose snapshot is older than the commit of the switch fails with 40001 when it reaches the group.
 * The gate is held to the end of the switch transaction (its two-phase commit).
 */
static void
part_gate(Part *p, int budget_ms)
{
	const char *lock_sql = "LOCK TABLE " KINGRES_SHARD_SCHEMA ".xg_gate_lock IN EXCLUSIVE MODE NOWAIT";
	TimestampTz until = TimestampTzPlusMilliseconds(GetCurrentTimestamp(), budget_ms);
	long		pause_us = 2000;

	while (!part_try_lock(p, lock_sql))
	{
		if (GetCurrentTimestamp() >= until)
			ereport(ERROR,
					(errcode(ERRCODE_LOCK_NOT_AVAILABLE),
					 errmsg("could not get the gate of the shard group of the %s node within %d ms", p->label, budget_ms),
					 errhint("A cross-group SERIALIZABLE transaction holds it; the move is tried again.")));
		CHECK_FOR_INTERRUPTS();
		pg_usleep(pause_us);
		pause_us = Min(pause_us * 2, 50000L);
	}
	part_exec(p, "SELECT " KINGRES_SHARD_SCHEMA ".xg_enter()");
}

C
$t =~ s/(\/\*\n \* The backends that hold a lock on one of the tables in a mode that conflicts)/$helper$1/ or die "a1";
my $use = <<'C';
	/*
	 * 1a. In enforce mode the participants' gates first, the lower group first (the order every cross-group transaction takes
	 * them in), before any table lock: a cross-group transaction holds its gates and then waits for table locks, never the
	 * other way round.
	 */
	if (kingres_shard_serializable_across_groups == KS_SER_ENFORCE)
	{
		if (source_group < target_group)
		{
			part_gate(&S, lock_ms);
			part_gate(&T, lock_ms);
		}
		else
		{
			part_gate(&T, lock_ms);
			part_gate(&S, lock_ms);
		}
	}
C
$t =~ s/(\tS = part_begin\("source", srchost, srcport, src_local, deadline, lock_ms\);\n)/$1$use/ or die "a2";
open my $o,'>:raw',$f or die; print $o $t; close $o;
