# kingres/research/phase8-spike/Makefile
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Spike of phase 8 (P8-S). A scratch extension, NOT part of the product build: it is
# built by hand with PGXS against a private PostgreSQL install:
#   make PG_CONFIG=<install>/bin/pg_config install

MODULE_big = av_spike
OBJS = src/av_spike.o
EXTENSION = av_spike
DATA = av_spike--1.0.sql
PGFILEDESC = "av_spike - spike of the atomic visibility snapshot swap (research only)"

PG_CONFIG ?= pg_config
PGXS := $(shell $(PG_CONFIG) --pgxs)
include $(PGXS)

PG_CPPFLAGS += -Isrc
