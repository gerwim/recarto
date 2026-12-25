#include "kernel.h"
#include <float.h>
#include <math.h>
#include <stdint.h>

// Every matrix has a multiple of 64 columns. Each dot product fits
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

#if RC_HAVE_VNNI
// Clang 18 and 19 can disable 512-bit instructions independently of
// the AVX-512 feature flags (including the release build with Zig).
#if defined(__clang__) && (__clang_major__ == 18 || __clang_major__ == 19)
#define RC_VNNI_TARGET __attribute__((target("avx512f,avx512vnni,evex512")))
#else
#define RC_VNNI_TARGET __attribute__((target("avx512f,avx512vnni")))
#endif

// Each group of four input bytes has 32 consecutive groups of
// weights, one per output. Each lane accumulates a complete channel
// so no horizontal reduction is needed.
typedef struct {
    __m512i lo, hi;
} channels;

RC_VNNI_TARGET
static inline channels dot32(channels sum, const int8_t *x, channels w) {
    // Load four possibly unaligned activations without aliasing them.
    int32_t word;
    __builtin_memcpy(&word, x, sizeof word);
    __m512i v = _mm512_set1_epi32(word);
    v = _mm512_xor_si512(v, _mm512_set1_epi8(-128));
    return (channels){
        _mm512_dpbusd_epi32(sum.lo, v, w.lo),
        _mm512_dpbusd_epi32(sum.hi, v, w.hi)
    };
}

RC_VNNI_TARGET
static inline void store16(float *dst, __m512i sum, float scale,
                           const float *ws, const float *bias) {
    __m512 v = _mm512_mul_ps(_mm512_cvtepi32_ps(sum), _mm512_set1_ps(scale));
    // Keep the scalar path's rounding before the bias addition. A
    // fused multiply-add can change later quantization thresholds.
    v = _mm512_mul_round_ps(v, _mm512_loadu_ps(ws), _MM_FROUND_TO_NEAREST_INT | _MM_FROUND_NO_EXC);
    _mm512_storeu_ps(dst, _mm512_add_ps(v, _mm512_loadu_ps(bias)));
}

RC_VNNI_TARGET
static inline void store32(float *dst, channels sum, float scale,
                           const float *ws, const float *bias) {
    store16(dst, sum.lo, scale, ws, bias);
    store16(dst + 16, sum.hi, scale, ws + 16, bias + 16);
}

RC_VNNI_TARGET
static void vnni(int tokens, int outputs, int cols,
                 const int8_t *x, const int8_t *w, const int32_t *offset,
                 const float *xs, const float *ws,
                 const float *bias, float *restrict dst) {
    for (int j = 0; j < outputs; j += 32) {
        const int8_t *b = w + j * cols;
        channels start = {_mm512_loadu_si512(offset + j), _mm512_loadu_si512(offset + j + 16)};
        for (int i = 0; i < tokens; i += 4) {
            const int8_t *a = x + i * cols;
            channels v0 = start, v1 = start, v2 = start, v3 = start;
            for (int k = 0; k < cols; k += 4) {
                const int8_t *p = b + k * 32;
                channels weights = {_mm512_loadu_si512(p), _mm512_loadu_si512(p + 64)};
                v0 = dot32(v0, a + k, weights);
                v1 = dot32(v1, a + cols + k, weights);
                v2 = dot32(v2, a + 2 * cols + k, weights);
                v3 = dot32(v3, a + 3 * cols + k, weights);
            }
            float *out = dst + i * outputs + j;
            store32(out, v0, xs[i], ws + j, bias + j);
            if (i + 1 < tokens) store32(out + outputs, v1, xs[i+1], ws + j, bias + j);
            if (i + 2 < tokens) store32(out + 2 * outputs, v2, xs[i+2], ws + j, bias + j);
            if (i + 3 < tokens) store32(out + 3 * outputs, v3, xs[i+3], ws + j, bias + j);
        }
    }
}
#endif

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
               const signed char *x, const unsigned char *weights, const int32_t *offset,
               const float *xs, const float *ws, const float *bias, float *restrict dst) {
    const int8_t *w = (const int8_t *)weights;
    (void)offset; // Only the VNNI kernel uses the unsigned-input correction.
#if RC_HAVE_VNNI
    if (kernel == RC_VNNI) {
        vnni(tokens, outputs, inputs, x, w, offset, xs, ws, bias, dst);
        return;
    }
#endif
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
                // Keep the eight independent sums explicit. A modulo
                // subscript here forces a scalar stack update on GCC.
                float dot[8] = {0};
                for (int j = 0; j < 32; j += 8) {
                    for (int lane = 0; lane < 8; ++lane)
                        dot[lane] += row[j + lane] * key[j + lane];
                }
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

#if RC_HAVE_VNNI
// Round using the same mode as rintf, then narrow sixteen values at once.
RC_VNNI_TARGET
static void quantize_row(const float *x, signed char *dst, int width, float inv) {
    const __m512 scale = _mm512_set1_ps(inv);
    for (int j = 0; j < width; j += 16) {
        __m512 v = _mm512_mul_ps(_mm512_loadu_ps(x + j), scale);
        _mm_storeu_si128((__m128i *)(dst + j), _mm512_cvtepi32_epi8(_mm512_cvtps_epi32(v)));
    }
}
#endif

// All model widths are multiples of 16. Independent maxima allow
// compilers to vectorize the reduction. Keep each row's own scale.
void rc_quantize(int kernel, int tokens, int width, const float *restrict x,
                 signed char *restrict dst, float *restrict scales) {
    (void)kernel; // No architecture-specific rounding path without VNNI.
    for (int i = 0; i < tokens; ++i) {
        float maxima[16] = {0};
        for (int j = 0; j < width; j += 16) {
            for (int k = 0; k < 16; ++k) {
                float v = fabsf(x[j + k]);
                if (v > maxima[k])
                    maxima[k] = v;
            }
        }
        float peak = 1e-12f;
        for (int j = 0; j < 16; ++j)
            if (maxima[j] > peak)
                peak = maxima[j];
        scales[i] = peak / 127;
        float inv = 1 / scales[i];
#if RC_HAVE_VNNI
        if (kernel == RC_VNNI) {
            quantize_row(x, dst, width, inv);
        } else
#endif
        {
            for (int j = 0; j < width; ++j)
                dst[j] = (signed char)rintf(x[j] * inv);
        }
        x += width;
        dst += width;
    }
}

// Add the optional residual and normalize each token independently.
// Preserve the summation order and double precision of the two moments.
void rc_norm(int rows, int width, float *restrict x, const float *residual,
             const float *scale, const float *bias) {
    for (int i = 0; i < rows; ++i) {
        if (residual) {
            for (int j = 0; j < width; ++j)
                x[j] += residual[j];
            residual += width;
        }
        double sum = 0, square = 0;
        for (int j = 0; j < width; ++j) {
            double v = x[j];
            sum += v;
            square += v * v;
        }
        double mean = sum / width;
        float inv = 1 / sqrt(square / width - mean * mean + 1e-12);
        for (int j = 0; j < width; ++j)
            x[j] = (x[j] - (float)mean) * inv * scale[j] + bias[j];
        x += width;
    }
}

#if RC_HAVE_VNNI
// Gather the bracketing points of each interval. Mask both lookups
// for values outside the table, including an index at the upper bound.
RC_VNNI_TARGET
static void gelu16(int n, float *restrict dst, const float *table, int resolution) {
    const __m512 zero = _mm512_setzero_ps();
    const __m512 step = _mm512_set1_ps(resolution);
    const __m512 center = _mm512_set1_ps(6 * resolution);
    const __m512i limit = _mm512_set1_epi32(12 * resolution);
    for (int i = 0; i < n; i += 16) {
        __m512 x = _mm512_loadu_ps(dst + i);
        __m512 p = _mm512_add_ps(_mm512_mul_ps(x, step), center);
        __m512i j = _mm512_cvttps_epi32(p);
        __mmask16 inside = _mm512_cmp_epu32_mask(j, limit, _MM_CMPINT_LT);
        __m512 low = _mm512_mask_i32gather_ps(zero, inside, j, table, 4);
        __m512 high = _mm512_mask_i32gather_ps(zero, inside, j, table + 1, 4);
        __m512 fraction = _mm512_sub_ps(p, _mm512_cvtepi32_ps(j));
        __m512 delta = _mm512_mul_round_ps(fraction, _mm512_sub_ps(high, low),
                                            _MM_FROUND_TO_NEAREST_INT | _MM_FROUND_NO_EXC);
        __m512 value = _mm512_mask_add_ps(_mm512_max_ps(x, zero), inside, low, delta);
        _mm512_storeu_ps(dst + i, value);
    }
}
#endif

void rc_gelu(int kernel, int n, float *restrict dst, const float *table, int resolution) {
    (void)kernel;
#if RC_HAVE_VNNI
    if (kernel == RC_VNNI && n % 16 == 0) {
        gelu16(n, dst, table, resolution);
        return;
    }
#endif
    for (int i = 0; i < n; ++i) {
        float x = dst[i];
        float p = x * resolution + 6 * resolution;
        if (p > -1 && p < 12 * resolution) {
            int j = (int)p;
            dst[i] = table[j] + (p - j) * (table[j+1] - table[j]);
        } else {
            dst[i] = fmaxf(0, x);
        }
    }
}

void rc_layer(int kernel, int n, int dim, int inner,
              float *hidden, float *tmp, float *expanded, signed char *quant, float *xscales,
              const unsigned char *q_w, const int32_t *q_off, const float *q_s, const float *q_b,
              const unsigned char *k_w, const int32_t *k_off, const float *k_s, const float *k_b,
              const unsigned char *v_w, const int32_t *v_off, const float *v_s, const float *v_b,
              const unsigned char *p_w, const int32_t *p_off, const float *p_s, const float *p_b,
              const float *attn_s, const float *attn_b,
              const unsigned char *up_w, const int32_t *up_off, const float *up_s, const float *up_b,
              const unsigned char *dn_w, const int32_t *dn_off, const float *dn_s, const float *dn_b,
              const float *out_s, const float *out_b,
              const float *gelu_table, int gelu_res) {
    int width = n * dim;
    float *query = expanded;
    float *key = expanded + width;
    float *value = expanded + 2 * width;
    float *mixed = expanded + 3 * width;

    rc_quantize(kernel, n, dim, hidden, quant, xscales);
    rc_linear(kernel, n, dim, dim, quant, q_w, q_off, xscales, q_s, q_b, query);
    rc_linear(kernel, n, dim, dim, quant, k_w, k_off, xscales, k_s, k_b, key);
    rc_linear(kernel, n, dim, dim, quant, v_w, v_off, xscales, v_s, v_b, value);
    rc_attention(n, dim, query, key, value, mixed);
    rc_quantize(kernel, n, dim, mixed, quant, xscales);
    rc_linear(kernel, n, dim, dim, quant, p_w, p_off, xscales, p_s, p_b, tmp);
    rc_norm(n, dim, tmp, hidden, attn_s, attn_b);

    rc_quantize(kernel, n, dim, tmp, quant, xscales);
    rc_linear(kernel, n, inner, dim, quant, up_w, up_off, xscales, up_s, up_b, expanded);
    rc_gelu(kernel, n * inner, expanded, gelu_table, gelu_res);
    rc_quantize(kernel, n, inner, expanded, quant, xscales);
    rc_linear(kernel, n, dim, inner, quant, dn_w, dn_off, xscales, dn_s, dn_b, hidden);
    rc_norm(n, dim, hidden, tmp, out_s, out_b);
}
