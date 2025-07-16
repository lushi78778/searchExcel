document.addEventListener('DOMContentLoaded', () => {
    // 元素獲取
    const zipFileInput = document.getElementById('zipFileInput');
    const uploadButton = document.getElementById('uploadButton');
    const uploadStatus = document.getElementById('uploadStatus');
    const uploadProgressArea = document.getElementById('uploadProgressArea');
    const uploadProgressBar = document.getElementById('uploadProgressBar');
    const uploadProgressText = document.getElementById('uploadProgressText');
    const searchInput = document.getElementById('searchInput');
    const searchButton = document.getElementById('searchButton');
    const searchStatus = document.getElementById('searchStatus');
    const resultsContainer = document.getElementById('resultsContainer');
    const rebuildButton = document.getElementById('rebuildButton');
    const clearButton = document.getElementById('clearButton');
    const managementStatus = document.getElementById('managementStatus');
    const rebuildProgressArea = document.getElementById('rebuildProgressArea');
    const rebuildProgressBar = document.getElementById('rebuildProgressBar');
    const rebuildProgressText = document.getElementById('rebuildProgressText');
    const logContainer = document.getElementById('logContainer');

    let currentAction = '';

    // SSE 事件監聽
    const eventSource = new EventSource('/api/system/progress');
    eventSource.onmessage = function(event) {
        try {
            const data = JSON.parse(event.data);
            if (data.message) {
                const logEntry = document.createElement('p');
                logEntry.className = `log-entry log-${(data.level || 'info').toLowerCase()}`;
                logEntry.textContent = `[${new Date().toLocaleTimeString()}] ${data.message}`;
                logContainer.appendChild(logEntry);
                logContainer.scrollTop = logContainer.scrollHeight;
            }
            let progressArea, progressBar, progressText;
            if (currentAction === 'upload') {
                progressArea = uploadProgressArea;
                progressBar = uploadProgressBar;
                progressText = uploadProgressText;
            } else if (currentAction === 'rebuild') {
                progressArea = rebuildProgressArea;
                progressBar = rebuildProgressBar;
                progressText = rebuildProgressText;
            } else { return; }
            progressArea.style.display = 'block';
            if (data.step === 'indexing') {
                const percentage = (data.total > 0) ? (data.processed / data.total) * 100 : 0;
                progressBar.value = percentage;
                progressText.textContent = `[${data.processed}/${data.total}] 正在索引: ${data.filename}`;
            } else if (data.step === 'finished') {
                progressBar.value = 100;
                progressText.textContent = data.message;
                currentAction = '';
            }
        } catch(e) { console.error("Error parsing SSE data: ", e); }
    };
    eventSource.onerror = function(err) {
        console.error("EventSource failed:", err);
        const logEntry = document.createElement('p');
        logEntry.className = 'log-entry log-error';
        logEntry.textContent = `[${new Date().toLocaleTimeString()}] 進度回報連接錯誤，請刷新頁面重試。`;
        logContainer.appendChild(logEntry);
        logContainer.scrollTop = logContainer.scrollHeight;
    };

    // 上傳邏輯
    uploadButton.addEventListener('click', async () => {
        const file = zipFileInput.files[0];
        if (!file) { uploadStatus.textContent = '請先選擇一個 ZIP 檔案！'; uploadStatus.style.color = 'red'; return; }
        currentAction = 'upload';
        managementStatus.textContent = ''; rebuildProgressArea.style.display = 'none'; logContainer.innerHTML = '';
        uploadStatus.textContent = '上傳中，請稍候...'; uploadStatus.style.color = 'blue';
        uploadProgressArea.style.display = 'block'; uploadProgressBar.value = 0; uploadProgressText.textContent = '準備上傳...';
        const formData = new FormData(); formData.append('file', file);
        try { const response = await fetch('/api/upload/zip', { method: 'POST', body: formData }); const result = await response.json();
            if (response.ok) { uploadStatus.textContent = `檔案 '${result.file_name}' 上傳成功！後端正在處理中...`; uploadStatus.style.color = 'green'; } else { uploadStatus.textContent = `上傳失敗: ${result.error}`; uploadStatus.style.color = 'red'; uploadProgressArea.style.display = 'none'; currentAction = ''; }
        } catch (error) { uploadStatus.textContent = `上傳時發生網路錯誤: ${error.message}`; uploadStatus.style.color = 'red'; uploadProgressArea.style.display = 'none'; currentAction = ''; }
    });

    // 搜尋邏輯
    const performSearch = async () => {
        const query = searchInput.value.trim();
        if (!query) { searchStatus.textContent = '請輸入搜尋關鍵字！'; searchStatus.style.color = 'red'; return; }
        searchStatus.textContent = '搜尋中...'; searchStatus.style.color = 'blue'; resultsContainer.innerHTML = '';
        try {
            const response = await fetch('/api/search', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ query: query }),
            });
            const result = await response.json();
            if (response.ok) {
                searchStatus.textContent = `找到 ${result.total_hits} 條結果。`;
                searchStatus.style.color = 'green';
                displayResults(result.results, query);
            } else {
                searchStatus.textContent = `搜尋失敗: ${result.error}`;
                searchStatus.style.color = 'red';
            }
        } catch (error) {
            searchStatus.textContent = `處理回應時發生錯誤: ${error.message}`;
            searchStatus.style.color = 'red';
        }
    };
    searchButton.addEventListener('click', performSearch);
    searchInput.addEventListener('keydown', (event) => { if (event.key === 'Enter') { performSearch(); } });

    // 管理邏輯
    rebuildButton.addEventListener('click', async () => {
        if (!confirm('此操作將清空現有全部索引，並重新掃描所有檔案，過程可能較長。確定要繼續嗎？')) { return; }
        currentAction = 'rebuild';
        uploadStatus.textContent = ''; uploadProgressArea.style.display = 'none'; logContainer.innerHTML = '';
        managementStatus.textContent = '請求已發送，後端正在完整重建索引...'; managementStatus.style.color = 'blue';
        rebuildProgressArea.style.display = 'block'; rebuildProgressBar.value = 0; rebuildProgressText.textContent = '準備重建...';
        try { const response = await fetch('/api/system/rebuild', { method: 'POST' }); const result = await response.json();
            if (response.ok) { managementStatus.textContent = result.message; managementStatus.style.color = 'green'; } else { managementStatus.textContent = `操作失敗: ${result.error}`; managementStatus.style.color = 'red'; rebuildProgressArea.style.display = 'none'; currentAction = ''; }
        } catch (error) { managementStatus.textContent = `發生網路錯誤: ${error.message}`; managementStatus.style.color = 'red'; rebuildProgressArea.style.display = 'none'; currentAction = ''; }
    });
    clearButton.addEventListener('click', async () => {
        if (!confirm('【警告】此操作將刪除所有已上傳的檔案和索引！您確定要繼續嗎？')) { return; }
        managementStatus.textContent = '正在清除所有資料...'; managementStatus.style.color = 'blue';
        try { const response = await fetch('/api/system/clear', { method: 'POST' }); const result = await response.json();
            if (response.ok) { managementStatus.textContent = result.message; managementStatus.style.color = 'green'; resultsContainer.innerHTML = '<p>資料已清除。請重新上傳檔案。</p>'; uploadStatus.textContent = ''; uploadProgressArea.style.display = 'none'; rebuildProgressArea.style.display = 'none'; logContainer.innerHTML = ''; } else { managementStatus.textContent = `操作失敗: ${result.error}`; managementStatus.style.color = 'red'; }
        } catch (error) { managementStatus.textContent = `發生網路錯誤: ${error.message}`; managementStatus.style.color = 'red'; }
    });

    // 結果顯示函數
    function displayResults(resultsObject, query) {
        resultsContainer.innerHTML = '';
        if (!resultsObject || Object.keys(resultsObject).length === 0) {
            resultsContainer.innerHTML = '<p>沒有找到任何相關結果。</p>';
            return;
        }
        const queries = query.split('\n').filter(q => q.trim() !== '');
        queries.forEach(q => {
            const groupTitle = document.createElement('h3');
            groupTitle.className = 'result-group-title';
            const specificResults = resultsObject[q];
            if (specificResults && specificResults.length > 0) {
                groupTitle.textContent = `${q} 的結果 (${specificResults.length} 條):`;
                resultsContainer.appendChild(groupTitle);
                specificResults.forEach(item => {
                    const resultItem = document.createElement('div');
                    resultItem.className = 'result-item';
                    const pathDiv = document.createElement('div');
                    pathDiv.className = 'path';
                    pathDiv.textContent = `${item.file_path} (工作表: ${item.sheet_name})`;
                    resultItem.appendChild(pathDiv);
                    const table = document.createElement('table');
                    table.className = 'result-table';
                    const thead = document.createElement('thead');
                    const headerRowEl = document.createElement('tr');
                    const headers = item.header || [];
                    headers.forEach(headerText => { const th = document.createElement('th'); th.textContent = headerText; headerRowEl.appendChild(th); });
                    thead.appendChild(headerRowEl);
                    table.appendChild(thead);
                    const tbody = document.createElement('tbody');
                    const dataTr = document.createElement('tr');
                    const dataCells = item.data_row || [];
                    const extraInfo = [];
                    dataCells.forEach(cellText => {
                        const td = document.createElement('td');
                        if (typeof cellText === 'string' && cellText.includes('\n')) {
                            extraInfo.push(cellText);
                            td.textContent = '';
                        } else {
                            try {
                                let text = cellText === null ? "" : cellText.toString();
                                if (text && text.toLowerCase().includes(q.toLowerCase())) {
                                    td.innerHTML = text.replace(new RegExp(q, 'gi'), (match) => `<b>${match}</b>`);
                                } else {
                                    td.textContent = text;
                                }
                            } catch(e) { td.textContent = cellText; }
                        }
                        dataTr.appendChild(td);
                    });
                    tbody.appendChild(dataTr);
                    table.appendChild(tbody);
                    resultItem.appendChild(table);
                    if (extraInfo.length > 0) {
                        const extraInfoDiv = document.createElement('div');
                        extraInfoDiv.className = 'extra-info';
                        extraInfo.forEach(text => { const p = document.createElement('p'); p.innerText = text; extraInfoDiv.appendChild(p); });
                        resultItem.appendChild(extraInfoDiv);
                    }
                    resultsContainer.appendChild(resultItem);
                });
            } else {
                groupTitle.textContent = `${q} 的結果:`;
                resultsContainer.appendChild(groupTitle);
                const noResultP = document.createElement('p');
                noResultP.textContent = '沒有找到相關結果。';
                resultsContainer.appendChild(noResultP);
            }
            const divider = document.createElement('hr');
            divider.className = 'result-divider';
            resultsContainer.appendChild(divider);
        });
    }
});