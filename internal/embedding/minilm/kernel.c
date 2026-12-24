#include "kernel.h"
#include <float.h>
#include <math.h>
#include <stdint.h>

// Every matrix has a multiple of 32 columns. Each dot product fits
// comfortably in int32 (at most 1536 * 127 * 127). Keep all kernels
// exactly equivalent until the common rescaling step.
typedef int32_t tile[4][4];

static void scalar(tile sums, const int8_t *x, const int8_t *w, int cols) {
    for (int i = 0; i < 4; ++i) {
        for (int j = 0; j < 4; ++j) {
            int32_t sum = 0;
            for (int k = 0; k < cols; ++k)
                sum += x[i * cols + k] * w[j * cols + k];
            sums[i][j] = sum;
        }
    }
}

#if defined(__ARM_FEATURE_DOTPROD)
#include <arm_neon.h>

static void neon(tile sums, const int8_t *x, const int8_t *w, int cols) {
    int32x4_t acc[4][4] = {0};
    for (int k = 0; k < cols; k += 16) {
        for (int i = 0; i < 4; ++i) {
            int8x16_t a = vld1q_s8(x + i * cols + k);
            for (int j = 0; j < 4; ++j)
                acc[i][j] = vdotq_s32(acc[i][j], a, vld1q_s8(w + j * cols + k));
        }
    }
    for (int i = 0; i < 4; ++i) {
        // Reduce all four results in order without moving scalar lanes.
        int32x4_t ab = vpaddq_s32(acc[i][0], acc[i][1]);
        int32x4_t cd = vpaddq_s32(acc[i][2], acc[i][3]);
        vst1q_s32(sums[i], vpaddq_s32(ab, cd));
    }
}
#endif

#if defined(__x86_64__) && (defined(__GNUC__) || defined(__clang__))
#include <immintrin.h>

// maddubs takes unsigned * signed. Transfer the activation sign to
// each weight. Pair sums are bounded by 2 * 127^2, so the intermediate
// 16-bit saturating addition is exact, even at both signed extremes.
__attribute__((target("avx2")))
static void avx2(tile sums, const int8_t *x, const int8_t *w, int cols) {
    const __m256i ones = _mm256_set1_epi16(1);
    for (int i = 0; i < 4; ++i) {
        __m256i acc[4] = {0};
        for (int k = 0; k < cols; k += 32) {
            __m256i a = _mm256_loadu_si256((const __m256i *)(x + i * cols + k));
            for (int j = 0; j < 4; ++j) {
                __m256i b = _mm256_loadu_si256((const __m256i *)(w + j * cols + k));
                __m256i pairs = _mm256_maddubs_epi16(_mm256_abs_epi8(a), _mm256_sign_epi8(b, a));
                acc[j] = _mm256_add_epi32(acc[j], _mm256_madd_epi16(pairs, ones));
            }
        }
        for (int j = 0; j < 4; ++j) {
            __m128i s = _mm_add_epi32(_mm256_castsi256_si128(acc[j]), _mm256_extracti128_si256(acc[j], 1));
            s = _mm_hadd_epi32(s, s);
            sums[i][j] = _mm_cvtsi128_si32(_mm_hadd_epi32(s, s));
        }
    }
}
#endif

void rc_linear(int kernel, int tokens, int outputs, int inputs,
               const signed char *x, const unsigned char *weights,
               const float *xs, const float *ws, const float *bias, float *restrict dst) {
    const int8_t *w = (const int8_t *)weights;
    // Reuse a block of weights across all token rows.
    for (int j = 0; j < outputs; j += 4) {
        for (int i = 0; i < tokens; i += 4) {
            tile sums;
            const int8_t *a = x + i * inputs;
            const int8_t *b = w + j * inputs;
            switch (kernel) {
#if defined(__ARM_FEATURE_DOTPROD)
            case RC_DOT: neon(sums, a, b, inputs); break;
#endif
#if defined(__x86_64__) && (defined(__GNUC__) || defined(__clang__))
            case RC_AVX2: avx2(sums, a, b, inputs); break;
#endif
            default: scalar(sums, a, b, inputs);
            }
            for (int p = 0; p < 4 && i + p < tokens; ++p) {
                for (int q = 0; q < 4; ++q)
                    dst[(i + p) * outputs + j + q] = sums[p][q] * xs[i + p] * ws[j + q] + bias[j + q];
            }
        }
    }
}

// Single sequence, 12 heads of 32 channels, no padding. Accumulate
// independent lanes so compilers can vectorize the inner products.
void rc_attention(int tokens, int width, const float *restrict q, const float *restrict k,
                  const float *restrict v, float *restrict dst) {
    for (int h = 0; h < width; h += 32) {
        for (int t = 0; t < tokens; ++t) {
            const float *row = q + t * width + h;
            float peak = -FLT_MAX;
            float scores[tokens];
            for (int i = 0; i < tokens; ++i) {
                const float *key = k + i * width + h;
                float dot[8] = {0};
                for (int j = 0; j < 32; ++j)
                    dot[j % 8] += row[j] * key[j];
                float s = 0;
                for (int j = 0; j < 8; ++j)
                    s += dot[j];
                scores[i] = s * (1.0f / sqrtf(32.0f));
                if (scores[i] > peak)
                    peak = scores[i];
            }

            // Compute exponentials before accumulating values so the output
            // vector can stay in registers across the complete row.
            float sum = 0;
            for (int i = 0; i < tokens; ++i) {
                float s = expf(scores[i] - peak);
                sum += s;
                scores[i] = s;
            }

            float out[32] = {0};
            for (int i = 0; i < tokens; ++i) {
                float s = scores[i];
                for (int j = 0; j < 32; ++j)
                    out[j] += s * v[i * width + h + j];
            }
            for (int j = 0; j < 32; ++j)
                dst[t * width + h + j] = out[j] / sum;
        }
    }
}

// All model widths are multiples of 16. Independent maxima allow
// compilers to vectorize the reduction. Keep each row's own scale.
void rc_quantize(int tokens, int width, const float *restrict x,
                 signed char *restrict dst, float *restrict scales) {
    for (int i = 0; i < tokens; ++i) {
        float maxima[16] = {0};
        for (int j = 0; j < width; j += 16) {
            for (int k = 0; k < 16; ++k) {
                float v = fabsf(x[j + k]);
                maxima[k] = fmaxf(v, maxima[k]);
            }
        }
        float peak = 1e-12f;
        for (int j = 0; j < 16; ++j)
            if (maxima[j] > peak)
                peak = maxima[j];
        scales[i] = peak / 127;
        float inv = 1 / scales[i];
        for (int j = 0; j < width; ++j)
            dst[j] = (signed char)rintf(x[j] * inv);
        x += width;
        dst += width;
    }
}
