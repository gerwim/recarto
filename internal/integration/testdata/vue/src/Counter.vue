<template>
  <span>{{ result }}</span>
</template>

<script setup lang="ts">
interface Item { //# def interface Item
  value: number;
}

const twice = (n: number) => n * 2; //# def function twice

function total(item: Item): number { //# def function total; ref Item
  return twice(item.value); //# ref twice; call total -> twice
}

const result = total({ value: 3 }); //# ref total
</script>

<style scoped>
span { color: teal; }
</style>
