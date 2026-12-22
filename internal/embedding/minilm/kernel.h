#pragma once

enum { RC_SCALAR, RC_DOT, RC_AVX2 };

void rc_quantize(int tokens, int width, const float *x, signed char *dst, float *scales);

void rc_linear(int kernel, int tokens, int outputs, int inputs,
               const signed char *x, const unsigned char *weights,
               const float *xs, const float *ws, const float *bias, float *dst);

void rc_attention(int tokens, int width, const float *q, const float *k,
                  const float *v, float *dst);
