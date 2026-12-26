/*
 * Encoder for the tests with the C version of FFmpeg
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
 * This program encodes samples and prints one line. Refer to the Go function codectest.EncodeSummary, which returns the same
 * line. Build the program in the same way as decode.c.
 *
 * Arguments: encoder sample_format channels sample_rate samples output [option value]...
 * The channels in the file "samples" alternate. The file "output" gets the packets if it is not "-", in the format that
 * decode.c reads. The variable REPEAT gives the number of times to encode the samples, to measure the speed.
 */

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "libavcodec/avcodec.h"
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
    int packets = 0, finished = 0;
    int64_t total = 0, time = 0;
    AVDictionary *options = NULL;

    if (argc < 7)
        return 2;
    av_log_set_level(AV_LOG_QUIET);
    const AVCodec *codec = avcodec_find_encoder_by_name(argv[1]);
    if (!codec)
        return 1;
    AVCodecContext *context = avcodec_alloc_context3(codec);
    context->sample_fmt     = av_get_sample_fmt(argv[2]);
    av_channel_layout_default(&context->ch_layout, atoi(argv[3]));
    context->sample_rate    = atoi(argv[4]);
    context->time_base      = (AVRational){ 1, context->sample_rate };
    context->flags         |= AV_CODEC_FLAG_BITEXACT;
    for (int i = 7; i + 1 < argc; i += 2)
        av_dict_set(&options, argv[i], argv[i + 1], 0);
    if (avcodec_open2(context, codec, &options) < 0) {
        puts("open error");
        return 0;
    }

    int channels = context->ch_layout.nb_channels, sample = av_get_bytes_per_sample(context->sample_fmt);
    int planar = av_sample_fmt_is_planar(context->sample_fmt), count = context->frame_size ? context->frame_size : 1024;
    FILE *input = fopen(argv[5], "rb"), *output = strcmp(argv[6], "-") ? fopen(argv[6], "wb") : NULL;
    char *buffer = malloc(count * channels * sample);
    AVPacket *packet = av_packet_alloc();
    AVFrame *frame   = av_frame_alloc();
    add(context->extradata, context->extradata_size);
    while (!finished) {
        int size = fread(buffer, channels * sample, count, input);
        /* Only the last frame can have fewer samples. */
        while (size < count && passes > 1) {
            passes--;
            rewind(input);
            size += fread(buffer + size * channels * sample, channels * sample, count - size, input);
        }
        if (size) {
            frame->nb_samples  = size;
            frame->format      = context->sample_fmt;
            frame->sample_rate = context->sample_rate;
            av_channel_layout_copy(&frame->ch_layout, &context->ch_layout);
            av_frame_get_buffer(frame, 0);
            frame->pts = time;
            time      += size;
            if (planar) {
                for (int i = 0; i < size * channels; i++)
                    memcpy(frame->extended_data[i % channels] + i / channels * sample, buffer + i * sample, sample);
            } else {
                memcpy(frame->data[0], buffer, size * channels * sample);
            }
            avcodec_send_frame(context, frame);
            av_frame_unref(frame);
        } else {
            finished = 1;
            avcodec_send_frame(context, NULL);
        }
        while (avcodec_receive_packet(context, packet) >= 0) {
            uint32_t bytes = packet->size;
            packets++;
            total += bytes;
            if (!repeat)
                add(packet->data, bytes);
            if (output) {
                fwrite(&bytes, 4, 1, output);
                fwrite(packet->data, 1, bytes, output);
            }
            av_packet_unref(packet);
        }
    }
    printf("%d %d %d %lld %d %d %lld %016llx\n", context->frame_size, context->block_align, context->bits_per_coded_sample,
           (long long)context->bit_rate, context->initial_padding, packets, (long long)total, (unsigned long long)checksum);
    return 0;
}
