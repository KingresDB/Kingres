// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package walcheck

import (
	"errors"
	"strings"
	"testing"
)

// fakeHost is a machine with a good WAL root; a test breaks one thing at a time.
type fakeHost struct {
	container bool
	facts     Facts
	missing   bool
	mounts    []Mount
	files     map[string]string // path -> content; a directory is listed by the entries below Root
	names     []string
	probeErr  error
	selinux   bool
	openErr   error
}

func good() *fakeHost {
	return &fakeHost{
		facts:  Facts{IsDir: true, Dev: 2, ParentDev: 1, UID: 999, Mode: 0o700, FsType: "ext4", FreeBytes: 100 << 30},
		mounts: []Mount{{Point: "/var/lib/kingres", Source: "/dev/sda1", FsType: "ext4"}, {Point: Root, Source: "/dev/sdb1", FsType: "ext4"}},
		files:  map[string]string{},
	}
}

func (f *fakeHost) InContainer() bool { return f.container }
func (f *fakeHost) Open(string) (Facts, bool, error) {
	return f.facts, !f.missing, f.openErr
}
func (f *fakeHost) Mounts() ([]Mount, error)      { return f.mounts, nil }
func (f *fakeHost) List(string) ([]string, error) { return f.names, nil }
func (f *fakeHost) ReadFile(p string) ([]byte, error) {
	if c, ok := f.files[p]; ok {
		return []byte(c), nil
	}
	return nil, errors.New("absent")
}
func (f *fakeHost) Probe(string) error     { return f.probeErr }
func (f *fakeHost) SELinuxEnforcing() bool { return f.selinux }
func (f *fakeHost) ServiceUID() int        { return 999 }

var opts = Options{Path: Root, ClusterID: "c1", ServerID: "s1"}

func code(r Result) string {
	if f, ok := r.First(); ok {
		return f.Code
	}
	return ""
}

func TestAGoodRootPassesAndReportsTheMount(t *testing.T) {
	r := Check(good(), opts)
	if !r.OK() || r.MountSource != "/dev/sdb1" || r.MountPoint != Root || r.FsType != "ext4" || r.FreeBytes == 0 {
		t.Fatalf("%+v", r)
	}
}

func TestEveryRefusalOfTheDesignHasItsCode(t *testing.T) {
	cases := map[string]struct {
		mod  func(*fakeHost, *Options)
		want string
	}{
		"container":                      {func(h *fakeHost, _ *Options) { h.container = true }, Container},
		"another path":                   {func(_ *fakeHost, o *Options) { o.Path = "/mnt/wal" }, OutsideWalRoot},
		"a path with a dot":              {func(_ *fakeHost, o *Options) { o.Path = Root + "/../wal" }, OutsideWalRoot},
		"a symbolic link":                {func(h *fakeHost, _ *Options) { h.facts.IsSymlink = true }, OutsideWalRoot},
		"a parent link":                  {func(h *fakeHost, _ *Options) { h.facts.ParentIsSymlink = true }, OutsideWalRoot},
		"missing":                        {func(h *fakeHost, _ *Options) { h.missing = true }, NotAMountPoint},
		"nothing mounted":                {func(h *fakeHost, _ *Options) { h.mounts = h.mounts[:1]; h.facts.Dev = 1 }, NotAMountPoint},
		"a directory of the data device": {func(h *fakeHost, _ *Options) { h.mounts = h.mounts[:1] }, NotAMountPoint},
		"a bind mount of the data":       {func(h *fakeHost, _ *Options) { h.facts.Dev = 1 }, SameDeviceAsData},
		"tmpfs":                          {func(h *fakeHost, _ *Options) { h.facts.FsType = "tmpfs" }, FilesystemNotSupported},
		"nfs":                            {func(h *fakeHost, _ *Options) { h.facts.FsType = "nfs" }, FilesystemNotSupported},
		"another owner":                  {func(h *fakeHost, _ *Options) { h.facts.UID = 0 }, NotOwned},
		"another mode":                   {func(h *fakeHost, _ *Options) { h.facts.Mode = 0o755 }, NotOwned},
		"foreign files":                  {func(h *fakeHost, _ *Options) { h.names = []string{"data.bin"} }, NotEmpty},
		"too small":                      {func(h *fakeHost, o *Options) { o.NeedBytes = 200 << 30 }, WalDeviceTooSmall},
		"not writable":                   {func(h *fakeHost, _ *Options) { h.probeErr = errors.New("denied") }, NotWritable},
		"selinux":                        {func(h *fakeHost, _ *Options) { h.probeErr = errors.New("denied"); h.selinux = true }, SELinuxContext},
	}
	for name, c := range cases {
		h, o := good(), opts
		c.mod(h, &o)
		if got := code(Check(h, o)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestTheMarkersDecideWhatIsOurs(t *testing.T) {
	// lost+found and our own root marker with an instance directory of ours: accepted.
	h := good()
	h.names = []string{"lost+found", RootMarker, "1"}
	h.files[Root+"/"+RootMarker] = MarkerText("c1", "s1")
	h.files[Root+"/1/"+InstanceMarker] = InstanceMarkerText("c1", 1, "tok")
	if r := Check(h, opts); !r.OK() || r.Foreign {
		t.Errorf("our own: %+v", r)
	}
	// An instance directory of another cluster beside our marker: refused.
	h.files[Root+"/1/"+InstanceMarker] = InstanceMarkerText("c2", 1, "tok")
	if got := code(Check(h, opts)); got != NotEmpty {
		t.Errorf("another cluster's instance: %q", got)
	}
	// An instance directory with no marker: refused.
	delete(h.files, Root+"/1/"+InstanceMarker)
	if got := code(Check(h, opts)); got != NotEmpty {
		t.Errorf("no instance marker: %q", got)
	}
	// The marker of another cluster with no instance directory (a reset server): accepted, and said to be foreign.
	h = good()
	h.names = []string{RootMarker}
	h.files[Root+"/"+RootMarker] = MarkerText("c0", "s0")
	if r := Check(h, opts); !r.OK() || !r.Foreign {
		t.Errorf("a reset server: %+v", r)
	}
	// The marker of another cluster with an instance directory beside it: refused, never used.
	h.names = []string{RootMarker, "1"}
	if got := code(Check(h, opts)); got != NotEmpty {
		t.Errorf("a foreign root in use: %q", got)
	}
	// A root marker that cannot be read is never taken for ours or for a reset server.
	h = good()
	h.names = []string{RootMarker}
	if got := code(Check(h, opts)); got != NotEmpty {
		t.Errorf("an unreadable marker: %q", got)
	}
}

func TestTheProbeIsNotMadeInARefusedDirectory(t *testing.T) {
	h := good()
	h.facts.UID = 0
	h.probeErr = errors.New("would be noise")
	for _, f := range Check(h, opts).Findings {
		if f.Code == NotWritable {
			t.Errorf("a probe finding next to a refusal: %+v", f)
		}
	}
}

func TestTheRefusalNamesTheRootAndTheRemedy(t *testing.T) {
	h, o := good(), opts
	o.Path = "/data/wal"
	f, _ := Check(h, o).First()
	if !strings.Contains(f.Text, Root) || !strings.Contains(strings.ToLower(f.Text), "mount") {
		t.Errorf("text %q", f.Text)
	}
}

// A probe file in the listing (of a check that runs now, or one that a kill left) is no foreign content of the root.
func TestAProbeFileInTheListingIsNotForeignContent(t *testing.T) {
	h := good()
	h.names = append(h.names, ProbePrefix+".1a2b3c", ProbePrefix)
	if r := (Local{Host: h}).Check(Options{Path: Root, ClusterID: "c1", ServerID: "s1"}); !r.OK() {
		t.Fatalf("a probe file refused the root: %+v", r.Findings)
	}
}
