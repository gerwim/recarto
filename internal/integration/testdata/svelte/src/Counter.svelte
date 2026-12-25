<script module>
  export function twice(n) { //# def function twice
    return n * 2;
  }
</script>

<script>
  function total(value) { //# def function total
    return twice(value); //# ref twice; call total -> twice
  }
  const result = total(3); //# ref total
</script>

<span>{result}</span>
