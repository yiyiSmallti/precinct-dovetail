// Command dovetail packs, signs, publishes, verifies and mirrors Dovetail plugin packages (Dovetail SPEC 2, PRD D1).
package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

const usage = `dovetail — first-party plugin market tooling

  dovetail keygen <prefix>                               write <prefix>.key and <prefix>.pub
  dovetail pack <package-dir> [-o dir]                   check package.json, run pnpm pack, check the tarball
  dovetail sign <file.tgz> -key k                        write <file.tgz>.sig
  dovetail publish <file.tgz>... -dir d -key k           copy signed packages into a static dir and re-sign index.json
  dovetail verify <file.tgz | index-dir | index-url> -pub p [-pub p2] [-dsh path]
  dovetail mirror <index-dir | index-url> <dest-dir> -pub p [-key k]

Packages are standard dsh plugin npm packages (Charter ADR 0001); signatures are Ed25519 detached .tgz.sig files.
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmds := map[string]func([]string) error{
		"keygen": keygen, "pack": pack, "sign": sign, "publish": publish, "verify": verify, "mirror": mirror,
	}
	cmd, ok := cmds[os.Args[1]]
	if !ok {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := cmd(os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "dovetail:", err)
		os.Exit(1)
	}
}

// parse lets flags appear before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 {
		return errors.New("usage: dovetail keygen <prefix>")
	}
	k, err := signing.Generate(pos[0])
	if err != nil {
		return err
	}
	fmt.Printf("key %s: %s.key (keep secret), %s.pub\n", k.ID, pos[0], pos[0])
	return nil
}

func lintError(what string, problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%s:\n  - %s", what, strings.Join(problems, "\n  - "))
}

func pack(args []string) error {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	out := fs.String("o", ".", "output directory")
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 {
		return errors.New("usage: dovetail pack <package-dir> [-o dir]")
	}
	m, err := pkgfile.ReadDir(pos[0])
	if err != nil {
		return err
	}
	if err := lintError(pos[0], pkgfile.Lint(m, nil)); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	absOut, _ := filepath.Abs(*out)
	// pack installs nothing; pnpm 11 still refuses bundleDependencies under
	// its default isolated linker unless the hoisted one is named.
	c := exec.Command("pnpm", "pack", "--config.node-linker=hoisted", "--pack-destination", absOut)
	c.Dir, c.Stdout, c.Stderr = pos[0], io.Discard, os.Stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("pnpm pack: %w", err)
	}
	// pnpm names scoped packages scope-name-version.tgz, the same as pkgfile.FileName.
	file := filepath.Join(absOut, pkgfile.FileName(m.Name, m.Version))
	if err := pkgfile.MarkExecutables(file, m.Executables()); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	p, err := pkgfile.Read(file)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if err := lintError(file, pkgfile.Lint(&p.Manifest, p.Files)); err != nil {
		os.Remove(file)
		return err
	}
	fmt.Println(file)
	return nil
}

// inspection is what reading a package file finds: sign and publish check every package this way before they write
// anything, so the files can be read at once (reading one is inflating it, which keeps a core busy).
type inspection struct {
	pkg  *pkgfile.Package
	sha  string
	size int64
	err  error
}

// inspect reads, lints and digests a package file.
func inspect(file string) inspection {
	p, err := pkgfile.Read(file)
	if err != nil {
		return inspection{err: fmt.Errorf("%s: %w", file, err)}
	}
	if err := lintError(file, pkgfile.Lint(&p.Manifest, p.Files)); err != nil {
		return inspection{err: err}
	}
	sha, size, err := signing.DigestFile(file)
	return inspection{pkg: p, sha: sha, size: size, err: err}
}

// width is how many packages are read at once.
func width() int { return min(max(runtime.GOMAXPROCS(0), 2), 8) }

// ordered runs work for 0..n-1 on up to width goroutines and hands each result to use in index order, so output and
// side effects stay in that order. At most width results are started but not yet used, which bounds what they hold, such
// as downloaded packages. Once use returns false no more work starts; what had started is waited for and given to discard.
func ordered[T any](n, width int, work func(int) T, use func(int, T) bool, discard func(T)) {
	results := make([]chan T, n)
	next, stopped := 0, false
	launch := func() {
		if next < n && !stopped {
			i := next
			next++
			results[i] = make(chan T, 1)
			go func() { results[i] <- work(i) }()
		}
	}
	for range width {
		launch()
	}
	for i := 0; i < next; i++ {
		r := <-results[i]
		if stopped {
			if discard != nil {
				discard(r)
			}
			continue
		}
		if !use(i, r) {
			stopped = true
			continue
		}
		launch()
	}
}

func writeSig(file string, priv ed25519.PrivateKey, sha string) error {
	return os.WriteFile(file+".sig", signing.SignPackage(priv, sha).Encode(), 0o644)
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	key := fs.String("key", "", "private key file")
	pos, err := parse(fs, args)
	if err != nil || len(pos) == 0 || *key == "" {
		return errors.New("usage: dovetail sign <file.tgz>... -key k")
	}
	priv, err := signing.LoadPrivate(*key)
	if err != nil {
		return err
	}
	var failed error
	ordered(len(pos), width(), func(i int) inspection { return inspect(pos[i]) }, func(i int, in inspection) bool {
		if in.err == nil {
			in.err = writeSig(pos[i], priv, in.sha)
		}
		if in.err != nil {
			failed = in.err
			return false
		}
		fmt.Println(pos[i] + ".sig")
		return true
	}, nil)
	return failed
}

// copyFile copies src to dst through dst.tmp. Both files are closed and an
// existing dst removed before the rename: Windows refuses to rename over a
// file that is open or that it cannot replace ("Access is denied").
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		in.Close()
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := errors.Join(out.Close(), in.Close())
	if err := errors.Join(copyErr, closeErr); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func publish(args []string) error {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	dir := fs.String("dir", "", "static directory holding index.json and packages/")
	key := fs.String("key", "", "private key that signs the index")
	pos, err := parse(fs, args)
	if err != nil || len(pos) == 0 || *dir == "" || *key == "" {
		return errors.New("usage: dovetail publish <file.tgz>... -dir d -key k")
	}
	priv, err := signing.LoadPrivate(*key)
	if err != nil {
		return err
	}
	pub := priv.Public().(ed25519.PublicKey)
	trusted := []signing.PublicKey{{ID: signing.KeyID(pub), Key: pub}}
	if err := os.MkdirAll(filepath.Join(*dir, "packages"), 0o755); err != nil {
		return err
	}
	ix, err := index.LoadDir(*dir)
	if err != nil {
		return err
	}
	now := time.Now()
	// Packages are read in parallel; what publishing writes happens one package at a time, in the order given.
	var failed error
	ordered(len(pos), width(), func(i int) inspection { return inspect(pos[i]) }, func(i int, in inspection) bool {
		if failed = in.err; failed == nil {
			failed = publishOne(pos[i], in, *dir, priv, trusted, ix, now)
		}
		return failed == nil
	}, nil)
	if failed != nil {
		return failed
	}
	if err := ix.Sign(priv, now); err != nil {
		return err
	}
	return ix.Save(*dir)
}

// publishOne adds a package read by inspect to ix and copies it, with its signature, into dir.
func publishOne(f string, in inspection, dir string, priv ed25519.PrivateKey, trusted []signing.PublicKey, ix *index.Index, now time.Time) error {
	p, sha, size := in.pkg, in.sha, in.size
	// Sign when there is no signature yet; an existing one must verify (it may be by another trusted key).
	if _, err := os.Stat(f + ".sig"); os.IsNotExist(err) {
		if err := writeSig(f, priv, sha); err != nil {
			return err
		}
	}
	sig, err := readSig(f + ".sig")
	if err != nil {
		return err
	}
	if _, err := signing.VerifyPackage(sig, sha, trusted); err != nil {
		return fmt.Errorf("%s.sig: %w", f, err)
	}
	name := pkgfile.FileName(p.Manifest.Name, p.Manifest.Version)
	v := index.Version{Version: p.Manifest.Version, SHA256: sha, Size: size, URL: "packages/" + name, SigURL: "packages/" + name + ".sig",
		PublishedAt: now.UTC().Format(time.RFC3339)}
	if err := ix.Add(&p.Manifest, v); err != nil {
		return err
	}
	if err := copyFile(f, filepath.Join(dir, "packages", name)); err != nil {
		return err
	}
	if err := copyFile(f+".sig", filepath.Join(dir, "packages", name+".sig")); err != nil {
		return err
	}
	fmt.Printf("published %s@%s\n", p.Manifest.Name, p.Manifest.Version)
	return nil
}

func readSig(path string) (signing.PackageSignature, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return signing.PackageSignature{}, err
	}
	return signing.ParsePackageSignature(b)
}

func readSigFrom(r io.ReadCloser) (signing.PackageSignature, error) {
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 1<<12))
	if err != nil {
		return signing.PackageSignature{}, err
	}
	return signing.ParsePackageSignature(b)
}

// checkPackage verifies one downloaded package against its index entry and trusted keys.
func checkPackage(file string, sig signing.PackageSignature, keys []signing.PublicKey, name string, v *index.Version) (string, error) {
	sha, size, err := signing.DigestFile(file)
	if err != nil {
		return "", err
	}
	if v != nil && (sha != v.SHA256 || size != v.Size) {
		return "", fmt.Errorf("contents do not match the index (sha256 %s… size %d, index says %s… size %d)", sha[:12], size, v.SHA256[:12], v.Size)
	}
	keyID, err := signing.VerifyPackage(sig, sha, keys)
	if err != nil {
		return "", err
	}
	p, err := pkgfile.Read(file)
	if err != nil {
		return "", err
	}
	if v != nil && (p.Manifest.Name != name || p.Manifest.Version != v.Version) {
		return "", fmt.Errorf("package.json says %s@%s, index says %s@%s", p.Manifest.Name, p.Manifest.Version, name, v.Version)
	}
	if err := lintError("package rules", pkgfile.Lint(&p.Manifest, p.Files)); err != nil {
		return "", err
	}
	return keyID, nil
}

func download(src *index.Source, ref, dst string) error {
	r, err := src.Fetch(ref)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// walk verifies the index and every package in it, calling keep for each verified package file.
func walk(loc string, keys []signing.PublicKey, keep func(p index.Plugin, v *index.Version, tgz string, sig signing.PackageSignature) error) (*index.Index, error) {
	src, err := index.Open(loc)
	if err != nil {
		return nil, err
	}
	ix, err := src.Load()
	if err != nil {
		return nil, err
	}
	keyID, err := ix.Verify(keys)
	if err != nil {
		return nil, fmt.Errorf("index signature: %w", err)
	}
	fmt.Printf("index ok: signed by %s at %s\n", keyID, ix.SignedAt)
	tmp, err := os.MkdirTemp("", "dovetail-verify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	type item struct {
		p index.Plugin
		v *index.Version
	}
	var items []item
	for _, p := range ix.Plugins {
		for i := range p.Versions {
			items = append(items, item{p, &p.Versions[i]})
		}
	}
	type checked struct {
		tgz string
		sig signing.PackageSignature
		by  string
		err error
	}
	// Packages are downloaded and checked in parallel, each in a directory of its own (two names may flatten to one
	// file name); keep runs and the results print one package at a time, in index order. Temporary space stays bounded
	// by the few packages being checked at once.
	failed := 0
	ordered(len(items), width(), func(n int) (c checked) {
		p, v := items[n].p, items[n].v
		dir := filepath.Join(tmp, strconv.Itoa(n))
		if c.err = os.Mkdir(dir, 0o700); c.err != nil {
			return c
		}
		c.tgz = filepath.Join(dir, pkgfile.FileName(p.Name, v.Version))
		c.err = download(src, v.URL, c.tgz)
		if c.err == nil {
			var r io.ReadCloser
			if r, c.err = src.Fetch(v.SigURL); c.err == nil {
				c.sig, c.err = readSigFrom(r)
			}
		}
		if c.err == nil {
			c.by, c.err = checkPackage(c.tgz, c.sig, keys, p.Name, v)
		}
		return c
	}, func(n int, c checked) bool {
		p, v := items[n].p, items[n].v
		err := c.err
		if err == nil && keep != nil {
			err = keep(p, v, c.tgz, c.sig)
		}
		os.RemoveAll(filepath.Join(tmp, strconv.Itoa(n)))
		if err != nil {
			failed++
			fmt.Printf("FAIL %s@%s: %v\n", p.Name, v.Version, err)
			return true
		}
		fmt.Printf("ok   %s@%s (key %s)\n", p.Name, v.Version, c.by)
		return true
	}, nil)
	if failed > 0 {
		return nil, fmt.Errorf("%d package(s) failed verification", failed)
	}
	return ix, nil
}

func verify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	var pubs multi
	fs.Var(&pubs, "pub", "trusted public key file (repeatable)")
	dsh := fs.String("dsh", "", "dsh executable: also install each package into a scratch profile and run --dump-config")
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 || len(pubs) == 0 {
		return errors.New("usage: dovetail verify <file.tgz | index-dir | index-url> -pub p [-dsh path]")
	}
	keys, err := signing.LoadPublicKeys(pubs)
	if err != nil {
		return err
	}
	target := pos[0]
	if strings.HasSuffix(target, ".tgz") {
		sig, err := readSig(target + ".sig")
		if err != nil {
			return err
		}
		by, err := checkPackage(target, sig, keys, "", nil)
		if err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
		fmt.Printf("ok   %s (key %s)\n", target, by)
		if *dsh != "" {
			return dshCheck(*dsh, target)
		}
		return nil
	}
	var keep func(index.Plugin, *index.Version, string, signing.PackageSignature) error
	if *dsh != "" {
		keep = func(_ index.Plugin, _ *index.Version, tgz string, _ signing.PackageSignature) error {
			return dshCheck(*dsh, tgz)
		}
	}
	_, err = walk(target, keys, keep)
	return err
}

// dshCheck installs a package into a scratch dsh profile the official way and previews the composed config.
// The exact dsh CLI shape is to be confirmed by validation week item 2 (Charter docs/validation-week.md).
func dshCheck(dsh, tgz string) error {
	home, err := os.MkdirTemp("", "dovetail-dsh-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	abs, _ := filepath.Abs(tgz)
	run := func(args ...string) error {
		c := exec.Command(dsh, args...)
		c.Env = append(os.Environ(), "DSH_HOME="+home)
		out, err := c.CombinedOutput()
		if err != nil {
			return fmt.Errorf("dsh %s: %w\n%s", strings.Join(args, " "), err, out)
		}
		return nil
	}
	if err := run("dovetail-check", "--from-default-profile", "sdk-minimal", "--dump-config"); err != nil {
		return err
	}
	if err := run("plugin", "--profile", "dovetail-check", "add", abs); err != nil {
		return err
	}
	if err := run("--profile", "dovetail-check", "--dump-config"); err != nil {
		return err
	}
	fmt.Printf("ok   %s installs into a dsh profile\n", filepath.Base(tgz))
	return nil
}

func mirror(args []string) error {
	fs := flag.NewFlagSet("mirror", flag.ContinueOnError)
	var pubs multi
	fs.Var(&pubs, "pub", "trusted public key file (repeatable)")
	key := fs.String("key", "", "re-sign the mirrored index with this key (needed only when the source index uses absolute URLs)")
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 2 || len(pubs) == 0 {
		return errors.New("usage: dovetail mirror <index-dir | index-url> <dest-dir> -pub p [-key k]")
	}
	keys, err := signing.LoadPublicKeys(pubs)
	if err != nil {
		return err
	}
	dest := pos[1]
	if err := os.MkdirAll(filepath.Join(dest, "packages"), 0o755); err != nil {
		return err
	}
	rewritten := false
	type claim struct{ name, sha string }
	owner := map[string]claim{} // destination file -> package (and contents) that claimed it
	ix, err := walk(pos[0], keys, func(p index.Plugin, v *index.Version, tgz string, sig signing.PackageSignature) error {
		name := pkgfile.FileName(p.Name, v.Version)
		if prev, ok := owner[name]; ok && prev.name != p.Name {
			return fmt.Errorf("%s@%s and %s both map to packages/%s; refusing to overwrite", p.Name, v.Version, prev.name, name)
		} else if ok && !strings.EqualFold(prev.sha, v.SHA256) {
			// The same name@version listed twice with different contents:
			// one file cannot hold both, and the index would not verify.
			return fmt.Errorf("%s@%s is listed twice with different contents; refusing to overwrite packages/%s", p.Name, v.Version, name)
		}
		owner[name] = claim{p.Name, v.SHA256}
		if v.URL != "packages/"+name || v.SigURL != "packages/"+name+".sig" {
			rewritten = true
			v.URL, v.SigURL = "packages/"+name, "packages/"+name+".sig"
		}
		if err := os.WriteFile(filepath.Join(dest, "packages", name+".sig"), sig.Encode(), 0o644); err != nil {
			return err
		}
		return copyFile(tgz, filepath.Join(dest, "packages", name))
	})
	if err != nil {
		return err
	}
	if rewritten {
		if *key == "" {
			return errors.New("source index uses non-canonical URLs; pass -key to re-sign the mirrored index")
		}
		priv, err := signing.LoadPrivate(*key)
		if err != nil {
			return err
		}
		if err := ix.Sign(priv, time.Now()); err != nil {
			return err
		}
	}
	if err := ix.Save(dest); err != nil {
		return err
	}
	fmt.Printf("mirrored %d plugin(s) to %s\n", len(ix.Plugins), dest)
	return nil
}
