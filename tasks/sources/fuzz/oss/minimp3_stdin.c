#define MINIMP3_IMPLEMENTATION
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "minimp3.h"

int main(void) {
	static unsigned char buf[65537];
	static mp3d_sample_t pcm[MINIMP3_MAX_SAMPLES_PER_FRAME];
	size_t n = fread(buf, 1, 65536, stdin);
	if (n < 4) {
		return 0;
	}
	mp3dec_t dec;
	mp3dec_init(&dec);
	mp3dec_frame_info_t info;
	memset(&info, 0, sizeof(info));
	const unsigned char *ptr = buf;
	size_t left = n;
	for (int i = 0; i < 64 && left > 0; i++) {
		int samples = mp3dec_decode_frame(&dec, ptr, (int)left, pcm, &info);
		if (info.frame_bytes <= 0) {
			ptr++;
			left--;
			continue;
		}
		(void)samples;
		ptr += (size_t)info.frame_bytes;
		left -= (size_t)info.frame_bytes;
	}
	return 0;
}
