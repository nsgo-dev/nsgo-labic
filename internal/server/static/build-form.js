// Proposes the default branch of the chosen repository, until someone types a ref.
(() => {
  for (const repository of document.querySelectorAll("select[data-branch-of]")) {
    const ref = document.getElementById(repository.dataset.branchOf);
    const branch = () => repository.selectedOptions[0]?.dataset.branch || "main";
    let proposed = branch();
    repository.addEventListener("change", () => {
      if (ref.value === "" || ref.value === proposed) {
        ref.value = branch();
      }
      proposed = branch();
    });
  }
})();
