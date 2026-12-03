/* Persistent-batch wrapper for the upstream C hunt drivers.
 *
 * Every one of the 63 C drivers under tasks/sources/fuzz/oss is the same shape:
 *
 *     int main(void) { char buf[N]; size_t n = fread(buf, 1, N-1, stdin); ... }
 *
 * The hunt loop used to spawn one process per input, so each input paid a process
 * spawn plus AddressSanitizer init. Measured on the cjson driver that is ~5.6 ms an
 * input, of which only ~0.6 ms is the parse under test: ~89% of the hunt hour went
 * to process startup, which is why the nightly rotate reported 55-72 exec/s.
 *
 * Here the driver is compiled with -Dmain=hackme_driver_once, turning its body into
 * a callable function, and this main pays the spawn once and then points stdin at
 * each input in turn. No driver source is touched. Same measurement: ~16k exec/s.
 *
 * Protocol
 *   in  (fd 3): 4-byte little-endian length, then that many bytes, repeated.
 *               A length of 0, or EOF, ends the run.
 *   out (fd 1): one 'k' per input the driver returned from.
 *
 * The ack is what keeps crash reporting exact. When the process dies mid-batch the
 * inputs already acked are known clean and the next unacked input is the suspect;
 * the caller then replays that one input through the ordinary one-shot path, which
 * stays the authoritative classifier. Nothing is reported from batch mode alone,
 * so persistent-mode state bleed between iterations cannot invent a finding.
 *
 * Inputs arrive on fd 3 rather than stdin because stdin is handed to the driver.
 */
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

/* The driver's main, renamed at compile time. */
int hackme_driver_once(void);

#define HACKME_PERSIST_MAX 65536

static int read_exact(unsigned char *p, size_t n) {
	size_t got = 0;
	while (got < n) {
		ssize_t r = read(3, p + got, n - got);
		if (r < 0) {
			if (errno == EINTR) continue;
			return 0;
		}
		if (r == 0) return 0;  /* EOF: the caller closed the feed */
		got += (size_t)r;
	}
	return 1;
}

/* -Dmain=hackme_driver_once is passed to the whole compiler invocation so the
 * driver and this file can be built in one command, the way the existing build
 * does it. Undo the rename here only, so the driver's main becomes the callable
 * and this one stays the real entry point. */
#ifdef main
#undef main
#endif

int main(void) {
	static unsigned char buf[HACKME_PERSIST_MAX];
	unsigned char hdr[4];
	FILE *saved = stdin;

	for (;;) {
		if (!read_exact(hdr, 4)) break;
		size_t n = (size_t)hdr[0] | ((size_t)hdr[1] << 8) |
		           ((size_t)hdr[2] << 16) | ((size_t)hdr[3] << 24);
		if (n == 0 || n > sizeof buf) break;
		if (!read_exact(buf, n)) break;

		FILE *m = fmemopen(buf, n, "rb");
		if (!m) break;
		stdin = m;
		(void)hackme_driver_once();
		/* How much of the input the driver actually read. A driver that does not
		 * take its input from stdin would compile and run here and consume
		 * nothing, and acking that would report "did not crash" for an input
		 * that was never tested — a fuzzer that silently checks nothing and
		 * calls the target CLEAN. Report it instead, so the caller stops
		 * batching this binary and goes back to the one-shot path. */
		long consumed = ftell(m);
		stdin = saved;
		fclose(m);

		if (consumed <= 0) {
			(void)!write(1, "x", 1);
			return 0;
		}
		/* Ack after the driver returns, so an ack means "this input survived". */
		if (write(1, "k", 1) != 1) break;
	}
	return 0;
}
