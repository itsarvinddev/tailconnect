#pragma once
#include <opus.h>

namespace win_opus {

constexpr int kRate = 48000;
constexpr int kChannels = 2;
constexpr int kFrameDurationMs = 20;
constexpr int kFrameSamples = (kRate * kFrameDurationMs) / 1000;
constexpr int kDefaultBitrateKbps = 96;
constexpr uint32_t kOggCRCPolynomial = 0x04c11db7u;
constexpr size_t kMaxSinglePagePacketBytes = 255 * 254;
constexpr uint8_t kOggFlagBOS = 0x02;

static uint32_t OggCRC(const uint8_t* data, size_t size) {
    static const auto table = [] {
        std::array<uint32_t, 256> t{};
        for (uint32_t i = 0; i < 256; ++i) {
            uint32_t r = i << 24;
            for (int b = 0; b < 8; ++b) r = (r & 0x80000000u) ? (r << 1) ^ kOggCRCPolynomial : r << 1;
            t[i] = r;
        }
        return t;
    }();
    uint32_t crc = 0;
    for (size_t i = 0; i < size; ++i) crc = (crc << 8) ^ table[((crc >> 24) ^ data[i]) & 0xff];
    return crc;
}

static void PutLE(uint8_t* p, uint64_t v, int bytes) {
    for (int i = 0; i < bytes; ++i) p[i] = static_cast<uint8_t>(v >> (8 * i));
}

class OggWriter {
    HANDLE out_;
    uint32_t serial_;
    uint32_t sequence_ = 0;
    std::vector<uint8_t> page_;
public:
    explicit OggWriter(HANDLE out) : out_(out), serial_(GetTickCount() ^ GetCurrentProcessId()) {}

    bool WritePacket(const uint8_t* packet, size_t size, uint64_t granule, uint8_t flags) {
        if (size > kMaxSinglePagePacketBytes) return false;
        const size_t lacing = size / 255 + 1;
        page_.assign(27 + lacing + size, 0);
        uint8_t* p = page_.data();
        std::memcpy(p, "OggS", 4);
        p[5] = flags;
        PutLE(p + 6, granule, 8);
        PutLE(p + 14, serial_, 4);
        PutLE(p + 18, sequence_++, 4);
        p[26] = static_cast<uint8_t>(lacing);
        for (size_t i = 0; i < lacing; ++i) p[27 + i] = static_cast<uint8_t>(i + 1 < lacing ? 255 : size % 255);
        std::memcpy(p + 27 + lacing, packet, size);
        PutLE(p + 22, OggCRC(p, page_.size()), 4);
        size_t done = 0;
        while (done < page_.size()) {
            DWORD written = 0;
            DWORD n = static_cast<DWORD>(page_.size() - done);
            if (!WriteFile(out_, p + done, n, &written, nullptr) || !written) return false;
            done += written;
        }
        return true;
    }
};

class Encoder {
    OpusEncoder* enc_ = nullptr;
    OggWriter ogg_;
    int16_t pcm_[kFrameSamples * kChannels]{};
    int filled_ = 0;
    uint64_t granule_ = 0;
    uint8_t packet_[4000];
public:
    explicit Encoder(HANDLE out) : ogg_(out) {}
    Encoder(const Encoder&) = delete;
    Encoder& operator=(const Encoder&) = delete;
    ~Encoder() { if (enc_) opus_encoder_destroy(enc_); }

    int Init(int bitrateKbps) {
        int err = OPUS_OK;
        enc_ = opus_encoder_create(kRate, kChannels, OPUS_APPLICATION_AUDIO, &err);
        if (err != OPUS_OK) return err;
        opus_encoder_ctl(enc_, OPUS_SET_BITRATE(bitrateKbps * 1000));
        opus_encoder_ctl(enc_, OPUS_SET_VBR(1));
        opus_encoder_ctl(enc_, OPUS_SET_VBR_CONSTRAINT(0));
        opus_encoder_ctl(enc_, OPUS_SET_COMPLEXITY(10));
        opus_encoder_ctl(enc_, OPUS_SET_INBAND_FEC(0));
        opus_encoder_ctl(enc_, OPUS_SET_PACKET_LOSS_PERC(0));
        return OPUS_OK;
    }

    bool WriteHeaders() {
        opus_int32 preSkip = 0;
        opus_encoder_ctl(enc_, OPUS_GET_LOOKAHEAD(&preSkip));
        uint8_t head[19] = {'O', 'p', 'u', 's', 'H', 'e', 'a', 'd', 1, kChannels};
        PutLE(head + 10, static_cast<uint16_t>(preSkip), 2);
        PutLE(head + 12, kRate, 4);
        if (!ogg_.WritePacket(head, sizeof(head), 0, kOggFlagBOS)) return false;
        const char* vendor = opus_get_version_string();
        const uint32_t vendorLen = static_cast<uint32_t>(std::strlen(vendor));
        std::vector<uint8_t> tags(16 + vendorLen, 0);
        std::memcpy(tags.data(), "OpusTags", 8);
        PutLE(tags.data() + 8, vendorLen, 4);
        std::memcpy(tags.data() + 12, vendor, vendorLen);
        return ogg_.WritePacket(tags.data(), tags.size(), 0, 0);
    }

    bool Push(const int16_t* pcm, size_t frames) {
        while (frames) {
            const size_t n = std::min(frames, static_cast<size_t>(kFrameSamples - filled_));
            int16_t* dst = pcm_ + filled_ * kChannels;
            if (pcm) {
                std::memcpy(dst, pcm, n * kChannels * sizeof(int16_t));
                pcm += n * kChannels;
            } else {
                std::memset(dst, 0, n * kChannels * sizeof(int16_t));
            }
            filled_ += static_cast<int>(n);
            frames -= n;
            if (filled_ < kFrameSamples) break;
            filled_ = 0;
            const opus_int32 size = opus_encode(enc_, pcm_, kFrameSamples, packet_, sizeof(packet_));
            if (size < 0) return false;
            granule_ += kFrameSamples;
            if (!ogg_.WritePacket(packet_, static_cast<size_t>(size), granule_, 0)) return false;
        }
        return true;
    }
};

static bool ParseBitrate(const char* text, int& kbps) {
    char* end = nullptr;
    long value = std::strtol(text, &end, 10);
    if (end == text || *end != 0 || value < 6 || value > 510) return false;
    kbps = static_cast<int>(value);
    return true;
}

static int RunSelfTest() {
    _setmode(_fileno(stdout), _O_BINARY);
    Encoder encoder(GetStdHandle(STD_OUTPUT_HANDLE));
    if (encoder.Init(kDefaultBitrateKbps) != OPUS_OK || !encoder.WriteHeaders()) return 1;
    std::vector<int16_t> tone(static_cast<size_t>(kRate) * kChannels);
    for (size_t i = 0; i < static_cast<size_t>(kRate); ++i) {
        const auto s = static_cast<int16_t>(8000.0 * std::sin(2.0 * 3.14159265358979 * 440.0 * static_cast<double>(i) / kRate));
        tone[2 * i] = s;
        tone[2 * i + 1] = s;
    }
    constexpr size_t kUnevenChunkSamples = 441;
    size_t at = 0;
    while (at < static_cast<size_t>(kRate)) {
        const size_t n = std::min<size_t>(kUnevenChunkSamples, kRate - at);
        if (!encoder.Push(tone.data() + at * kChannels, n)) return 1;
        at += n;
    }
    return 0;
}

static bool Available() {
    int err = OPUS_OK;
    OpusEncoder* enc = opus_encoder_create(kRate, kChannels, OPUS_APPLICATION_AUDIO, &err);
    if (enc) opus_encoder_destroy(enc);
    return err == OPUS_OK;
}

}
