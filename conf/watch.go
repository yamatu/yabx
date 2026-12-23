package conf

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

// reloadDelay is how long the watcher waits before reading the file again, so a
// config tool that is still writing is not read half way. It is a variable so a
// test does not have to wait five seconds per reload.
var reloadDelay = 5 * time.Second

// Watch watches the main config and DNS files, plus any optional extra files
// (such as /etc/V2bX/ur/bindings.json). Optional files are watched via their
// parent directory when present so atomic rewrites and newly created files are
// picked up reliably without failing startup when the file does not exist yet.
func (p *Conf) Watch(filePath, xDnsPath string, sDnsPath string, reload func(), optionalFiles ...string) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("new watcher error: %s", err)
	}

	optionalByDir := make(map[string]map[string]bool)
	for _, opt := range optionalFiles {
		opt = strings.TrimSpace(opt)
		if opt == "" {
			continue
		}
		dir := filepath.Dir(opt)
		base := filepath.Base(opt)
		if optionalByDir[dir] == nil {
			optionalByDir[dir] = make(map[string]bool)
		}
		optionalByDir[dir][base] = true
	}

	go func() {
		var pre time.Time
		defer watcher.Close()
		for {
			select {
			case e := <-watcher.Events:
				if e.Has(fsnotify.Chmod) {
					continue
				}
				// Filter directory-level events so unrelated temp files inside
				// optional watched directories do not trigger spurious reloads.
				evDir := filepath.Dir(e.Name)
				evBase := filepath.Base(strings.TrimSuffix(e.Name, "~"))
				if wanted, watchedDir := optionalByDir[evDir]; watchedDir {
					isCoreFile := e.Name == filePath ||
						(xDnsPath != "" && e.Name == xDnsPath) ||
						(sDnsPath != "" && e.Name == sDnsPath)
					if !isCoreFile && !wanted[evBase] {
						continue
					}
				}
				if pre.Add(10 * time.Second).After(time.Now()) {
					continue
				}
				pre = time.Now()
				go func(changedName string) {
					time.Sleep(reloadDelay)
					base := filepath.Base(strings.TrimSuffix(changedName, "~"))
					switch {
					case (xDnsPath != "" && base == filepath.Base(xDnsPath)) || (sDnsPath != "" && base == filepath.Base(sDnsPath)):
						log.Println("DNS file changed, reloading...")
					case optionalByDir[filepath.Dir(changedName)][base]:
						log.Printf("residential config %s changed, reloading...", base)
					default:
						log.Println("config file changed, reloading...")
					}
					*p = *New()
					err := p.LoadFromPath(filePath)
					if err != nil {
						log.Printf("reload config error: %s", err)
					}
					reload()
					log.Println("reload config success")
				}(e.Name)
			case err := <-watcher.Errors:
				if err != nil {
					log.Printf("File watcher error: %s", err)
				}
			}
		}
	}()
	err = watcher.Add(filePath)
	if err != nil {
		return fmt.Errorf("watch file error: %s", err)
	}
	if xDnsPath != "" {
		err = watcher.Add(xDnsPath)
		if err != nil {
			return fmt.Errorf("watch dns file error: %s", err)
		}
	}
	if sDnsPath != "" {
		err = watcher.Add(sDnsPath)
		if err != nil {
			return fmt.Errorf("watch dns file error: %s", err)
		}
	}
	for dir := range optionalByDir {
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			if addErr := watcher.Add(dir); addErr != nil {
				log.Printf("watch optional dir %s warning: %v", dir, addErr)
			}
		}
	}
	return nil
}
