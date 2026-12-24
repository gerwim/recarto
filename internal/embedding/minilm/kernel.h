#pragma once
#include <stdint.h>

enum { RC_SCALAR, RC_DOT, RC_AVX2, RC_VNNI };

#if defined(__x86_64__) && ((defined(__GNUC__) && __GNUC__ >= 9) || \
                            (defined(__clang_major__) && __clang_major__ >= 9))
#define RC_HAVE_VNNI 1
#else
#define RC_HAVE_VNNI 0
#endif

void rc_quantize(int kernel, int tokens, int width, const float *x, signed char *dst, float *scales);

void rc_linear(int kernel, int tokens, int outputs, int inputs,
               const signed char *x, const unsigned char *weights, const int32_t *offset,
               const float *xs, const float *ws, const float *bias, float *dst);

void rc_attention(int tokens, int width, const float *q, const float *k,
                  const float *v, float *dst);

void rc_norm(int rows, int width, float *x, const float *residual,
             const float *scale, const float *bias);

void rc_gelu(int kernel, int n, float *dst, const float *table, int resolution);
