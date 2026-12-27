package program

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"math"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/fcstd"
)

// allowedFailures is how many designs of the baseline may fail before the converter is not good enough.
const allowedFailures = 6

// CheckConverter converts a whole library, and can compare the outer dimensions with recorded ones.
type CheckConverter struct {
	Library  string `required:"" type:"existingdir" help:"Folder of designs; it is only read"`
	Baseline string `type:"existingfile" help:"JSON object: SHA-256 of a design to its [x, y, z] in mm. Without it, one design that can be converted is enough"`
	Socket   string `xor:"converter" required:"" help:"Unix socket that starts a converter for each connection"`
	Exec     string `xor:"converter" required:"" help:"Command that runs a converter, split at spaces. A podman run needs --log-driver=none -a stdin -a stdout, or every result is copied to the journal"`
	Jobs     int    `default:"2" help:"Conversions at once"`
}

// checked is the outcome for one design.
type checked struct {
	path  string
	hash  string
	links []string // that lead to nothing
	reply convert.Reply
	took  time.Duration
}

// Run fails if the converter is not good enough.
func (c *CheckConverter) Run(ctx context.Context) error {
	var baseline map[string][3]float64
	if c.Baseline != "" {
		b, err := os.ReadFile(c.Baseline)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &baseline); err != nil {
			return fmt.Errorf("reading %s: %w", c.Baseline, err)
		}
	}
	root, err := os.OpenRoot(c.Library)
	if err != nil {
		return err
	}
	defer root.Close()
	designs, err := findDesigns(root)
	if err != nil {
		return err
	}
	client := &convert.Client{Dial: convert.Socket(c.Socket)}
	if c.Exec != "" {
		client.Dial = convert.Command(strings.Fields(c.Exec)...)
	}

	start := time.Now()
	batches := make(chan []string)
	results := make(chan checked)
	var workers sync.WaitGroup
	for range max(c.Jobs, 1) {
		workers.Go(func() {
			for batch := range batches {
				checkBatch(ctx, client, root, batch, results)
			}
		})
	}
	go func() {
		for batch := range slices.Chunk(designs, convert.MaxBatch) {
			batches <- batch
		}
		close(batches)
		workers.Wait()
		close(results)
	}()
	return report(results, baseline, start)
}

func findDesigns(root *os.Root) ([]string, error) {
	var out []string
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && strings.HasPrefix(d.Name(), ".") && p != ".":
			return fs.SkipDir
		case d.Type().IsRegular() && strings.EqualFold(path.Ext(p), ".FCStd"):
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

// checkBatch sends one result for each design, whatever happens to the connection.
func checkBatch(ctx context.Context, client *convert.Client, root *os.Root, batch []string, results chan<- checked) {
	pending := make(map[string]*checked)
	for _, p := range batch {
		pending[p] = &checked{path: p}
	}
	last := time.Now()
	finish := func(r convert.Reply) {
		d := pending[r.ID]
		delete(pending, r.ID)
		d.reply, d.took = r, time.Since(last)
		last = time.Now()
		results <- *d
	}
	err := client.Batch(ctx, requests(ctx, root, batch, pending, finish), finish)
	for _, p := range batch {
		if pending[p] != nil {
			finish(convert.Reply{ID: p, Reason: "failed", Detail: fmt.Sprintf("the batch broke off: %v", err)})
		}
	}
}

// requests opens each design's files only while that design is being converted.
func requests(ctx context.Context, root *os.Root, batch []string, pending map[string]*checked, finish func(convert.Reply)) iter.Seq[convert.Request] {
	return func(yield func(convert.Request) bool) {
		for _, p := range batch {
			files, more, err := openDesign(ctx, root, p, pending[p])
			if err != nil {
				finish(convert.Reply{ID: p, Reason: "failed", Detail: err.Error()})
				continue
			}
			ok := yield(convert.Request{ID: p, Op: "preview", Main: p, Files: files})
			more()
			if !ok {
				return
			}
		}
	}
}

func openDesign(ctx context.Context, root *os.Root, p string, d *checked) (files []convert.File, closeAll func(), err error) {
	var opened []*os.File
	closeOpened := func() {
		for _, f := range opened {
			_ = f.Close()
		}
	}
	defer func() {
		if err != nil {
			closeOpened()
		}
	}()
	paths, missing, err := fcstd.Closure(ctx, root, p)
	if err != nil {
		return nil, nil, err
	}
	d.links = missing
	for i, name := range paths {
		f, err := root.Open(name)
		if err != nil {
			return nil, nil, err
		}
		opened = append(opened, f)
		if i == 0 {
			h := sha256.New()
			if _, err := io.Copy(h, f); err != nil {
				return nil, nil, err
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return nil, nil, err
			}
			d.hash = hex.EncodeToString(h.Sum(nil))
		}
		info, err := f.Stat()
		if err != nil {
			return nil, nil, err
		}
		files = append(files, convert.File{Path: name, Data: f, Size: info.Size()})
	}
	return files, closeOpened, nil
}

// report prints what became of each design. A nil baseline is none.
func report(results <-chan checked, baseline map[string][3]float64, start time.Time) error {
	reasons := map[string]int{}
	var total, worked, failed, mismatched, brokenLinks int
	var times []checked
	seen := map[string]bool{}
	for d := range results {
		total++
		reasons[d.reply.Reason]++
		if len(d.links) > 0 {
			brokenLinks++
			fmt.Printf("broken links in %s: %s\n", d.path, strings.Join(d.links, ", "))
		}
		want, known := baseline[d.hash]
		seen[d.hash] = true
		if d.reply.Reason != "" {
			if d.reply.Reason == "empty" {
				worked++
			}
			fmt.Printf("%s (baseline: %t): %s: %s\n", d.reply.Reason, known, d.path, d.reply.Detail)
			if known {
				failed++
			}
		} else if got, err := meshSize(d.reply.Data); err != nil {
			fmt.Printf("bad mesh (baseline: %t): %s: %v\n", known, d.path, err)
			if known {
				failed++
			}
		} else {
			worked++
			if known && !sameSize(got, want) {
				fmt.Printf("mismatch: %s: %.3f, expected %.3f\n", d.path, got, want)
				mismatched++
			}
		}
		d.reply = convert.Reply{}
		times = append(times, d)
	}
	absent := 0
	for h := range baseline {
		if !seen[h] {
			absent++
		}
	}
	slices.SortFunc(times, func(a, b checked) int { return int(b.took - a.took) })
	for _, d := range times[:min(5, len(times))] {
		fmt.Printf("slow: %.1f s: %s\n", d.took.Seconds(), d.path)
	}
	if total > 0 {
		fmt.Printf("%d designs in %.0f s, median %.1f s: %d converted, %d empty, %d failed, %d timed out, %d with broken links\n",
			total, time.Since(start).Seconds(), times[total/2].took.Seconds(),
			reasons[""], reasons["empty"], reasons["failed"], reasons["timeout"], brokenLinks)
	}
	if baseline == nil {
		if worked == 0 {
			return errors.New("the converter did not convert anything")
		}
		fmt.Println("the converter works")
		return nil
	}
	fmt.Printf("baseline of %d: %d failed, %d with another size, %d not in this library\n", len(baseline), failed, mismatched, absent)
	if failed+absent > allowedFailures || mismatched > 0 {
		return errors.New("the converter does not match the baseline")
	}
	fmt.Println("pass")
	return nil
}

// meshSize reads the outer dimensions from a raw mesh, in mm.
func meshSize(b []byte) ([3]float64, error) {
	var h struct {
		Vertices, Triangles uint32
		Size                [3]float32
		Max                 float32
	}
	n, err := binary.Decode(b, binary.LittleEndian, &h)
	if err != nil {
		return [3]float64{}, err
	}
	if want := uint64(n) + 12*uint64(h.Triangles) + 6*uint64(h.Vertices); uint64(len(b)) != want {
		return [3]float64{}, fmt.Errorf("mesh of %d bytes should have %d", len(b), want)
	}
	return [3]float64{float64(h.Size[0]), float64(h.Size[1]), float64(h.Size[2])}, nil
}

// sameSize allows 0.1 mm or 0.1 %, whichever is larger.
func sameSize(got, want [3]float64) bool {
	for i := range want {
		if !(math.Abs(got[i]-want[i]) <= max(0.1, 0.001*want[i])) { // so that NaN is not the same
			return false
		}
	}
	return true
}
