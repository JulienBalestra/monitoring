package dnslogs

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/JulienBalestra/monitoring/pkg/collector"
	"github.com/JulienBalestra/monitoring/pkg/collector/collectors/dnsmasq/exported"
	"github.com/JulienBalestra/monitoring/pkg/metrics"
	"github.com/JulienBalestra/monitoring/pkg/tagger"
	"go.uber.org/zap"
)

const (
	CollectorName = "dnsmasq-log"

	dnsmasqDateFormat  = "2006Jan 2 15:04:05"
	dnsmasqQueryMetric = "dnsmasq.dns.query"

	optionLogFacilityKey = "log-facility-file"

	localhostIP = "127.0.0.1"

	defaultPollInterval = time.Second
	// after this many polls without new lines, check if the file was rotated
	defaultStalePolls = 30
)

type Collector struct {
	conf     *collector.Config
	measures *metrics.Measures

	firstSep, secondSep, fromSep []byte
	startTailing                 time.Time
	// caughtUp is set by the first line logged after startTailing: the next lines are newer, their date isn't parsed
	caughtUp bool
	// keyBuf builds the key of the counters, without allocating when the key exists
	keyBuf   []byte
	leaseTag *tagger.Tag

	ignoreDomains map[string]struct{}

	now          func() time.Time
	pollInterval time.Duration
	stalePolls   int
}

// position is where tail stopped reading a file: reopening the same file resumes there.
type position struct {
	file   os.FileInfo
	offset int64
}

type dnsQuery struct {
	queryType string
	domain    string
	ipAddress string
	count     float64
}

func newLog(conf *collector.Config) *Collector {
	return &Collector{
		conf:     conf,
		measures: metrics.NewMeasures(conf.MetricsClient.ChanSeries),

		firstSep:  []byte("]: query["),
		secondSep: []byte("] "),
		fromSep:   []byte(" from "),
		leaseTag:  tagger.NewTagUnsafe(exported.LeaseKey, tagger.MissingTagValue),

		// these domains are ignored and not submitted as metrics
		ignoreDomains: map[string]struct{}{
			exported.HitsQueryBind:       {},
			exported.MissesQueryBind:     {},
			exported.InsertionsQueryBind: {},
			exported.EvictionsQueryBind:  {},
			exported.CachesizeQueryBind:  {},
		},

		now:          time.Now,
		pollInterval: defaultPollInterval,
		stalePolls:   defaultStalePolls,
	}
}

func NewDnsMasqLog(conf *collector.Config) collector.Collector {
	return collector.WithDefaults(newLog(conf))
}

func (c *Collector) SubmittedSeries() float64 {
	return c.measures.GetTotalSubmittedSeries()
}

func (c *Collector) DefaultTags() []string {
	return []string{
		"collector:" + CollectorName,
	}
}

func (c *Collector) Tags() []string {
	return collector.HostTags(c.conf)
}

func (c *Collector) DefaultOptions() map[string]string {
	return map[string]string{
		/*
			dnsmasq configfile:
			log-queries
			log-facility=/tmp/dnsmasq.log
		*/
		optionLogFacilityKey: "/tmp/dnsmasq.log",
	}
}

func (c *Collector) DefaultCollectInterval() time.Duration {
	return time.Second * 10
}

func (c *Collector) IsDaemon() bool { return true }

func (c *Collector) Config() *collector.Config {
	return c.conf
}

func (c *Collector) Name() string {
	return CollectorName
}

func (c *Collector) queryToSample(now time.Time, hostTags []string, query *dnsQuery) *metrics.Sample {
	tags := append(c.conf.Tagger.GetUnstableWithDefault(query.ipAddress, c.leaseTag), hostTags...)
	tags = append(tags, "domain:"+query.domain, "type:"+query.queryType)
	return &metrics.Sample{
		Name:  dnsmasqQueryMetric,
		Value: query.count,
		Time:  now,
		Host:  c.conf.Host,
		Tags:  tags,
	}
}

// sleep waits for d, it returns false when ctx is done first.
func sleep(ctx context.Context, timer *time.Timer, d time.Duration) bool {
	timer.Reset(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return false
	case <-timer.C:
		return true
	}
}

func (c *Collector) Collect(ctx context.Context) error {
	// buffered: the tail goroutine doesn't wait for each line to be processed
	lineCh := make(chan []byte, 64)

	firstStart := true
	wg := sync.WaitGroup{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		var pos position
		for ctx.Err() == nil {
			dnsmasqLogQueriesFile, ok := c.conf.Options[optionLogFacilityKey]
			if !ok {
				zap.L().Error("missing option", zap.String("options", optionLogFacilityKey))
				sleep(ctx, timer, time.Minute)
				continue
			}
			err := c.tail(ctx, lineCh, dnsmasqLogQueriesFile, firstStart, &pos)
			if err != nil {
				zap.L().Error("failed tailing", zap.Error(err))
				sleep(ctx, timer, time.Second)
			}
			firstStart = false
		}
	}()

	// 127.0.0.1 can do dns query: updated at each tick, the tagger purges the entities left alone
	localhost := tagger.NewTagUnsafe(exported.LeaseKey, "localhost")
	c.conf.Tagger.Update(localhostIP, localhost)
	c.startTailing = c.now()
	queries := make(map[string]*dnsQuery)
	samples := make(map[uint64]*metrics.Sample)

	ticker := time.NewTicker(c.conf.CollectInterval)
	defer ticker.Stop()
	zctx := zap.L().With(
		zap.String("collection", c.Name()),
	)
	for {
		select {
		case <-ctx.Done():
			// tail stops sending once ctx is done
			wg.Wait()
			zctx.Info("end of collection")
			return nil

		case <-ticker.C:
			c.conf.Tagger.Update(localhostIP, localhost)
			if len(queries) == 0 {
				continue
			}
			var err error
			now, hostTags := time.Now(), c.Tags()
			// the ip address isn't a tag: queries of ip addresses with the same tags, like without lease, are one series
			clear(samples)
			for _, query := range queries {
				sample := c.queryToSample(now, hostTags, query)
				h := sample.Hash()
				if same, ok := samples[h]; ok {
					same.Value += sample.Value
					continue
				}
				samples[h] = sample
			}
			for _, sample := range samples {
				// the queries are counted during the collect interval
				err = c.measures.IncrWithInterval(sample, c.conf.CollectInterval)
				// TODO self telemetry
				if err == nil {
					continue
				}
				zctx.Error("failed to run collection", zap.Error(err))
			}
			clear(queries)
			c.measures.Purge()
			if err != nil {
				continue
			}
			zctx.Debug("ok")

		case line := <-lineCh:
			c.processLine(queries, line)
		}
	}
}

// tail sends the lines of f to ch until ctx is done, f is truncated, or f is rotated.
// With end, it starts at the end of f. Otherwise it starts at pos when f is the file of pos, like after an error,
// so the lines aren't counted again, or at the beginning of f. It updates pos when it returns.
func (c *Collector) tail(ctx context.Context, ch chan<- []byte, f string, end bool, pos *position) error {
	file, err := os.Open(f)
	if err != nil {
		return err
	}
	defer file.Close()

	opened, err := file.Stat()
	if err != nil {
		return err
	}
	var offset int64
	switch {
	case end:
		offset, err = file.Seek(0, io.SeekEnd)
	case pos.file != nil && os.SameFile(pos.file, opened) && opened.Size() >= pos.offset:
		offset, err = file.Seek(pos.offset, io.SeekStart)
	}
	if err != nil {
		return err
	}
	// offset counts the bytes of the sent lines: a partial line is read again after a reopen
	defer func() {
		pos.file, pos.offset = opened, offset
	}()

	reader := bufio.NewReaderSize(file, 1024*6)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	var prevSize int64
	var partial []byte
	stalingFileCount := 0
	for ctx.Err() == nil {
		line, err := reader.ReadBytes('\n')
		if err == nil {
			if len(partial) > 0 {
				line = append(partial, line...)
				partial = nil
			}
			select {
			case ch <- line:
				offset += int64(len(line))
			case <-ctx.Done():
				return nil
			}
			continue
		}
		if err != io.EOF {
			return err
		}
		if len(line) > 0 {
			// the end of this line isn't written yet
			partial = append(partial, line...)
		}
		s, err := file.Stat()
		if err != nil {
			return err
		}
		if s.Size() < prevSize {
			// read it again from the beginning
			offset = 0
			zap.L().Info("truncated file",
				zap.String("file", f),
				zap.Int64("currentSize", s.Size()),
				zap.Int64("previousSize", prevSize),
				zap.Int("stalingFileCount", stalingFileCount),
			)
			return nil
		}
		if !sleep(ctx, timer, c.pollInterval) {
			return nil
		}
		if s.Size() > prevSize {
			prevSize = s.Size()
			stalingFileCount = 0
			continue
		}
		if stalingFileCount < c.stalePolls {
			stalingFileCount++
			continue
		}
		stalingFileCount = 0
		current, err := os.Stat(f)
		if err == nil && os.SameFile(s, current) {
			// no new line for a while, but it's still the same file: reopening it would count its lines again
			continue
		}
		zap.L().Info("rotated file",
			zap.String("file", f),
			zap.Int64("size", s.Size()),
			zap.Error(err),
		)
		return nil
	}
	return nil
}

// parseTime parses the date of a dnsmasq line, "Apr 20 21:35:07", which has no year.
func (c *Collector) parseTime(b []byte) (time.Time, error) {
	now := c.now()
	t, err := time.ParseInLocation(dnsmasqDateFormat, strconv.Itoa(now.Year())+string(b), now.Location())
	if err != nil {
		return t, err
	}
	if t.After(now.Add(time.Hour * 24)) {
		// logged last year, like on Dec 31 when it's now Jan 1
		t = t.AddDate(-1, 0, 0)
	}
	return t, nil
}

// processLine counts a dnsmasq query line:
//
//	Apr 20 21:35:07 dnsmasq[967]: query[A] api.datadoghq.com from 192.168.1.1
func (c *Collector) processLine(counters map[string]*dnsQuery, line []byte) {
	// minimal len of a dnsquery
	if len(line) < 53 {
		return
	}
	if !c.caughtUp {
		t, err := c.parseTime(line[:15])
		if err != nil {
			zap.L().Error("failed to parse date in line", zap.Error(err), zap.ByteString("line", line))
			return
		}
		if !c.startTailing.Before(t) {
			return
		}
		c.caughtUp = true
	}
	beginQueryType := bytes.Index(line, c.firstSep)
	if beginQueryType == -1 {
		return
	}
	beginQueryType += len(c.firstSep)
	endQueryType := bytes.Index(line[beginQueryType:], c.secondSep)
	if endQueryType == -1 {
		return
	}
	endQueryType += beginQueryType
	queryType := line[beginQueryType:endQueryType]
	endQueryType += len(c.secondSep)
	// api.datadoghq.com from 192.168.1.1
	//                  ^
	endOfQuery := bytes.IndexByte(line[endQueryType:], ' ')
	if endOfQuery == -1 {
		return
	}
	endOfQuery += endQueryType
	query := line[endQueryType:endOfQuery]
	// api.datadoghq.com
	//              ^
	lastQueryDot := bytes.LastIndexByte(query, '.')
	if lastQueryDot == -1 {
		return
	}
	// api.datadoghq.com
	//    ^ returns -1 when there is no other dot, so adding 1 == 0
	eventualDot := bytes.LastIndexByte(query[:lastQueryDot], '.')
	domain := query[eventualDot+1:]
	if _, ok := c.ignoreDomains[string(domain)]; ok {
		return
	}
	// from 192.168.1.1\n
	if !bytes.HasPrefix(line[endOfQuery:], c.fromSep) {
		return
	}
	ipAddress := bytes.TrimRight(line[endOfQuery+len(c.fromSep):], "\r\n")

	c.keyBuf = appendQueryKey(c.keyBuf[:0], queryType, domain, ipAddress)
	// the string conversion of a map index doesn't allocate
	m, ok := counters[string(c.keyBuf)]
	if ok {
		m.count++
		return
	}
	counters[string(c.keyBuf)] = &dnsQuery{
		queryType: string(queryType),
		domain:    string(domain),
		ipAddress: string(ipAddress),
		count:     1,
	}
}

// appendQueryKey appends the key of a query to b, the fields are separated by a byte absent from them.
func appendQueryKey(b, queryType, domain, ipAddress []byte) []byte {
	b = append(b, queryType...)
	b = append(b, 0)
	b = append(b, domain...)
	b = append(b, 0)
	return append(b, ipAddress...)
}
