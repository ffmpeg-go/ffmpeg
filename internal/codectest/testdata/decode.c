/*
 * Decoder for the tests with the C version of FFmpeg
 *
 * This file is part of ffmpeg-go.
 *
 * ffmpeg-go is free software; you can redistribute it and/or
 * modify it under the terms of the GNU Lesser General Public
 * License as published by the Free Software Foundation; either
 * version 2.1 of the License, or (at your option) any later version.
 *
 * ffmpeg-go is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
 * Lesser General Public License for more details.
 */

/*
 * This program decodes packets and prints one line: the sample format, the number of frames, the number of samples, the number
 * of errors, and a checksum of the samples. The Go function codectest.Summary returns the same line.
 *
 * Build it in the directory of a static FFmpeg build:
 *   cc -O2 -I. -o decode decode.c libavcodec/libavcodec.a libswresample/libswresample.a libavutil/libavutil.a -lm -lz -lpthread
 *
 * Arguments: decoder channels bits block_align sample_rate extradata packets output [option value]...
 * The extradata has hexadecimal digits. The file "packets" has the size of each packet in 4 bytes, and then its data. The file
 * "output" gets the samples if it is not "-". The variable REPEAT gives the number of times to decode the packets, to measure
 * the speed.
 */

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "libavcodec/avcodec.h"
#include "libavutil/cpu.h"
#include "libavutil/opt.h"

/* The FNV-1a checksum of the output. */
static uint64_t checksum = 14695981039346656037ULL;

/**
 * Add data to the checksum.
 *
 * @param data the data
 * @param size the number of bytes
 */
static void add(const uint8_t *data, int size)
{
    for (int i = 0; i < size; i++)
        checksum = (checksum ^ data[i]) * 1099511628211ULL;
}

int main(int argc, char **argv)
{
    const char *repeat = getenv("REPEAT");
    int passes = repeat ? atoi(repeat) : 1;
    int frames = 0, errors = 0, finished = 0;
    int64_t samples = 0, time = 0;
    uint32_t size;

    if (argc < 9)
        return 2;
    av_log_set_level(AV_LOG_QUIET);
    if (!repeat)
        av_force_cpu_flags(0); /* The port has the same results as the C code, not as the assembly code. */
    const AVCodec *codec = avcodec_find_decoder_by_name(argv[1]);
    if (!codec)
        return 1;
    AVCodecContext *context = avcodec_alloc_context3(codec);
    av_channel_layout_default(&context->ch_layout, atoi(argv[2]));
    context->bits_per_coded_sample = atoi(argv[3]);
    context->block_align           = atoi(argv[4]);
    context->sample_rate           = atoi(argv[5]);
    context->flags                |= AV_CODEC_FLAG_BITEXACT;
    context->thread_count          = 1;
    context->extradata_size        = strlen(argv[6]) / 2;
    if (context->extradata_size) {
        context->extradata = av_mallocz(context->extradata_size + AV_INPUT_BUFFER_PADDING_SIZE);
        for (int i = 0; i < context->extradata_size; i++)
            sscanf(argv[6] + 2 * i, "%2hhx", context->extradata + i);
    }
    for (int i = 9; i + 1 < argc; i += 2)
        if (!strcmp(argv[i], "tag"))
            context->codec_tag = atoi(argv[i + 1]);
        else
            av_opt_set(context, argv[i], argv[i + 1], AV_OPT_SEARCH_CHILDREN);
    if (avcodec_open2(context, codec, NULL) < 0) {
        puts("open error");
        return 0;
    }

    FILE *input = fopen(argv[7], "rb"), *output = strcmp(argv[8], "-") ? fopen(argv[8], "wb") : NULL;
    AVPacket *packet = av_packet_alloc();
    AVFrame *frame   = av_frame_alloc();
    while (!finished) {
        int result;
        if (fread(&size, 4, 1, input) == 1) {
            av_new_packet(packet, size);
            if (fread(packet->data, 1, size, input) != size)
                return 1;
            packet->pts = time++;
            errors += avcodec_send_packet(context, packet) < 0;
            av_packet_unref(packet);
        } else if (--passes > 0) {
            rewind(input);
            continue;
        } else {
            finished = 1;
            avcodec_send_packet(context, NULL);
        }
        while ((result = avcodec_receive_frame(context, frame)) >= 0) {
            int channels = frame->ch_layout.nb_channels, planar = av_sample_fmt_is_planar(frame->format);
            int bytes = frame->nb_samples * av_get_bytes_per_sample(frame->format) * (planar ? 1 : channels);
            for (int i = 0; i < (planar ? channels : 1); i++) {
                if (!repeat)
                    add(frame->extended_data[i], bytes);
                if (output)
                    fwrite(frame->extended_data[i], 1, bytes, output);
            }
            frames++;
            samples += frame->nb_samples;
            av_frame_unref(frame);
        }
        errors += result != AVERROR(EAGAIN) && result != AVERROR_EOF;
    }
    printf("%s %d %lld %d %016llx\n", context->sample_fmt >= 0 ? av_get_sample_fmt_name(context->sample_fmt) : "none",
           frames, (long long)samples, errors, (unsigned long long)checksum);
    return 0;
}
