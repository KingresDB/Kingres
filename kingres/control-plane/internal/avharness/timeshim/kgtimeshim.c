/*
 * SPDX-License-Identifier: AGPL-3.0-only
 * Copyright (c) 2026, RooyeKhat Media Co
 *
 * kgtimeshim: an LD_PRELOAD library for the fault-injection harness of phase 8 (avharness).
 *
 * It lets a test move the clocks that one PostgreSQL instance sees, without root and without touching the host:
 * the wall clock (CLOCK_REALTIME, gettimeofday, time), the boot clock (CLOCK_BOOTTIME) and the monotonic clock
 * (CLOCK_MONOTONIC) each have an offset, in nanoseconds, in a 24-byte file that the harness writes while the
 * instance runs.  The file named by KG_TIMESHIM_FILE is mapped read-only at the first clock call; without the
 * variable, or when the file cannot be mapped, the library does nothing.
 *
 *   offset 0   int64   added to CLOCK_REALTIME (and gettimeofday, time)
 *   offset 8   int64   added to CLOCK_BOOTTIME
 *   offset 16  int64   added to CLOCK_MONOTONIC
 *
 * A suspended virtual machine moves the first two forward and leaves the third alone: the harness does the same
 * (VMPause).  The library is built by the harness with: gcc -shared -fPIC -O2 -o kgtimeshim.so kgtimeshim.c -ldl
 */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdlib.h>
#include <sys/mman.h>
#include <sys/time.h>
#include <time.h>
#include <unistd.h>

static int (*real_clock_gettime)(clockid_t, struct timespec *);
static int (*real_gettimeofday)(struct timeval *, void *);
static time_t (*real_time)(time_t *);
static volatile const int64_t *offsets;
static int initialised;

static void
init(void)
{
	const char *path;
	int			fd;
	void	   *p;

	if (initialised)
		return;
	initialised = 1;
	real_clock_gettime = dlsym(RTLD_NEXT, "clock_gettime");
	real_gettimeofday = dlsym(RTLD_NEXT, "gettimeofday");
	real_time = dlsym(RTLD_NEXT, "time");
	path = getenv("KG_TIMESHIM_FILE");
	if (path == NULL)
		return;
	fd = open(path, O_RDONLY);
	if (fd < 0)
		return;
	p = mmap(NULL, 24, PROT_READ, MAP_SHARED, fd, 0);
	close(fd);
	if (p != MAP_FAILED)
		offsets = (volatile const int64_t *) p;
}

__attribute__((constructor)) static void
ctor(void)
{
	init();
}

static int64_t
offset_of(clockid_t id)
{
	if (offsets == NULL)
		return 0;
	switch (id)
	{
		case CLOCK_REALTIME:
		case CLOCK_REALTIME_COARSE:
			return offsets[0];
		case CLOCK_BOOTTIME:
			return offsets[1];
		case CLOCK_MONOTONIC:
		case CLOCK_MONOTONIC_COARSE:
		case CLOCK_MONOTONIC_RAW:
			return offsets[2];
		default:
			return 0;
	}
}

int
clock_gettime(clockid_t id, struct timespec *ts)
{
	int			rc;
	int64_t		off;

	init();
	rc = real_clock_gettime(id, ts);
	if (rc != 0)
		return rc;
	off = offset_of(id);
	if (off != 0)
	{
		int64_t		ns = (int64_t) ts->tv_nsec + off % 1000000000LL;

		ts->tv_sec += off / 1000000000LL;
		if (ns >= 1000000000LL)
		{
			ns -= 1000000000LL;
			ts->tv_sec++;
		}
		else if (ns < 0)
		{
			ns += 1000000000LL;
			ts->tv_sec--;
		}
		ts->tv_nsec = ns;
	}
	return 0;
}

int
gettimeofday(struct timeval *tv, void *tz)
{
	int			rc;

	init();
	rc = real_gettimeofday(tv, tz);
	if (rc == 0 && tv != NULL && offsets != NULL && offsets[0] != 0)
	{
		int64_t		us = (int64_t) tv->tv_usec + (offsets[0] % 1000000000LL) / 1000;

		tv->tv_sec += offsets[0] / 1000000000LL;
		if (us >= 1000000)
		{
			us -= 1000000;
			tv->tv_sec++;
		}
		else if (us < 0)
		{
			us += 1000000;
			tv->tv_sec--;
		}
		tv->tv_usec = us;
	}
	return rc;
}

time_t
time(time_t *t)
{
	time_t		r;

	init();
	r = real_time(NULL);
	if (offsets != NULL)
		r += offsets[0] / 1000000000LL;
	if (t != NULL)
		*t = r;
	return r;
}
