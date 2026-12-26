/*
 * Recorder of audio streams for the comparison with the C version of FFmpeg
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
 * This program copies the packets of an audio stream from a file to a "recorded stream", decodes them, and writes the result.
 * The Go function codectest.CheckRecordings decodes the same packets. Thus it can test a decoder without a demuxer.
 *
 * Build it in the directory of a static FFmpeg build:
 *   cc -O2 -I. -ISOURCE -o record record.c libavformat/libavformat.a libavcodec/libavcodec.a libswresample/libswresample.a \
 *      libavutil/libavutil.a -lm -lz -lbz2 -lpthread
 *
 * Arguments: input output packets [option value]...
 * "packets" is the largest number of packets, or 0 for all. The options are for the demuxer and the decoder. The option "f"
 * selects the demuxer, "c" the decoder and "stream" the index of the stream. The program uses the C code of FFmpeg and not the
 * assembly code.
 *
 * The program makes these files:
 *   output.stream  The recorded stream. The first line has the decoder and the format of the stream. Then the size of each
 *                  packet follows in 4 bytes with its data.
 *   output.sum     One line: the format, the numbers of channels, the sample rate, the numbers of frames, samples and errors, and a checksum of the samples.
 *   output.raw     The samples. The channels alternate.
 */

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "libavcodec/avcodec.h"
#include "libavformat/avformat.h"
#include "libavutil/cpu.h"
#include "libavutil/opt.h"

/* The FNV-1a checksum of the output. */
static uint64_t checksum = 14695981039346656037ULL;
static FILE *raw;
static int frames, errors, channels, format = -1, rate;
static int64_t samples;

/**
 * Receive all frames that the decoder can make now.
 *
 * @param context the decoder
 * @param frame   memory for a frame
 */
static void receive(AVCodecContext *context, AVFrame *frame)
{
    int result;
    while ((result = avcodec_receive_frame(context, frame)) >= 0) {
        int size = av_get_bytes_per_sample(frame->format), planar = av_sample_fmt_is_planar(frame->format);
        format   = frame->format;
        channels = frame->ch_layout.nb_channels;
        rate     = frame->sample_rate;
        for (int i = 0; i < frame->nb_samples * channels; i++) {
            const uint8_t *data = planar ? frame->extended_data[i % channels] + i / channels * size : frame->data[0] + i * size;
            for (int j = 0; j < size; j++)
                checksum = (checksum ^ data[j]) * 1099511628211ULL;
            fwrite(data, 1, size, raw);
        }
        frames++;
        samples += frame->nb_samples;
        av_frame_unref(frame);
    }
    errors += result != AVERROR(EAGAIN) && result != AVERROR_EOF;
}

/**
 * Open an output file.
 *
 * @param name      the name without the extension
 * @param extension the extension
 */
static FILE *create(const char *name, const char *extension)
{
    char path[4096];
    snprintf(path, sizeof(path), "%s.%s", name, extension);
    FILE *file = fopen(path, "wb");
    if (!file)
        exit(1);
    return file;
}

int main(int argc, char **argv)
{
    AVFormatContext *input = NULL;
    AVDictionary *options = NULL, *decoder_options = NULL;
    const AVInputFormat *demuxer = NULL;
    const AVCodec *codec = NULL;
    int index = -1, count = 0;

    if (argc < 4)
        return 2;
    av_log_set_level(getenv("VERBOSE") ? AV_LOG_VERBOSE : AV_LOG_QUIET);
    av_force_cpu_flags(0);
    for (int i = 4; i + 1 < argc; i += 2) {
        if (!strcmp(argv[i], "f"))
            demuxer = av_find_input_format(argv[i + 1]);
        else if (!strcmp(argv[i], "c"))
            codec = avcodec_find_decoder_by_name(argv[i + 1]);
        else if (!strcmp(argv[i], "stream"))
            index = atoi(argv[i + 1]);
        else {
            av_dict_set(&options, argv[i], argv[i + 1], 0);
            av_dict_set(&decoder_options, argv[i], argv[i + 1], 0);
        }
    }
    if (avformat_open_input(&input, argv[1], demuxer, &options) < 0)
        return 3;
    avformat_find_stream_info(input, NULL);
    if (index < 0)
        index = av_find_best_stream(input, AVMEDIA_TYPE_AUDIO, -1, -1, NULL, 0);
    if (index < 0)
        return 4;
    AVCodecParameters *p = input->streams[index]->codecpar;
    if (!codec)
        codec = avcodec_find_decoder(p->codec_id);
    if (!codec)
        return 5;

    FILE *stream = create(argv[2], "stream"), *sum = create(argv[2], "sum");
    raw = create(argv[2], "raw");
    fprintf(stream, "%s %d %#llx %d %d %d %lld %#x ", codec->name, p->ch_layout.nb_channels,
            p->ch_layout.order == AV_CHANNEL_ORDER_NATIVE ? (unsigned long long)p->ch_layout.u.mask : 0ULL,
            p->sample_rate, p->bits_per_coded_sample, p->block_align, (long long)p->bit_rate, p->codec_tag);
    for (int i = 0; i < p->extradata_size; i++)
        fprintf(stream, "%02x", p->extradata[i]);
    fputs(p->extradata_size ? "" : "-", stream);
    for (const AVDictionaryEntry *e = NULL; (e = av_dict_iterate(decoder_options, e));)
        if (codec->priv_class && av_opt_find((void *)&codec->priv_class, e->key, NULL, 0, AV_OPT_SEARCH_FAKE_OBJ))
            fprintf(stream, " %s=%s", e->key, e->value);
    fputc('\n', stream);

    AVCodecContext *context = avcodec_alloc_context3(codec);
    avcodec_parameters_to_context(context, p);
    context->flags       |= AV_CODEC_FLAG_BITEXACT;
    context->thread_count = 1;
    if (avcodec_open2(context, codec, &decoder_options) < 0) {
        fputs("open error\n", sum);
        return 0;
    }

    AVPacket *packet = av_packet_alloc();
    AVFrame *frame   = av_frame_alloc();
    int limit        = atoi(argv[3]);
    while ((!limit || count < limit) && av_read_frame(input, packet) >= 0) {
        if (packet->stream_index == index) {
            uint32_t size = packet->size;
            fwrite(&size, 4, 1, stream);
            fwrite(packet->data, 1, size, stream);
            av_packet_free_side_data(packet); /* The recorded stream has no side data. */
            errors += avcodec_send_packet(context, packet) < 0;
            receive(context, frame);
            count++;
        }
        av_packet_unref(packet);
    }
    avcodec_send_packet(context, NULL);
    receive(context, frame);
    fprintf(sum, "%s %d %d %d %lld %d %016llx\n", format >= 0 ? av_get_sample_fmt_name(format) : "none", channels, rate,
            frames, (long long)samples, errors, (unsigned long long)checksum);
    return fclose(raw) || fclose(sum) || fclose(stream);
}
