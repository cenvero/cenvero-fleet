// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Fleet.Core.Books;
using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

/// <summary>
/// One playbook: its steps as a path and beside it where it runs, what it asks and the
/// button that starts it. While it runs, what happens takes the place of the path.
/// </summary>
public sealed partial class BookPage : Page, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private PlaybookModel books = null!;
    private RunView run = null!;
    private BookEditorView? editor;
    private string? shownBook, shownInputs, shownRun;
    private bool showsRun, filling;

    public BookPage()
    {
        InitializeComponent();
        SizeChanged += (_, args) =>
        {
            // Where there is no room for two columns, where and how come first.
            var narrow = args.NewSize.Width < 940;
            Columns.ColumnDefinitions[1].Width = new GridLength(narrow ? 0 : 340);
            Columns.ColumnSpacing = narrow ? 0 : 84;
            Grid.SetColumn(Go, narrow ? 0 : 1);
            Grid.SetRow(Left, narrow ? 1 : 0);
            Go.MaxWidth = narrow ? 460 : double.PositiveInfinity;
            Go.HorizontalAlignment = narrow ? HorizontalAlignment.Left : HorizontalAlignment.Stretch;
            Go.MinWidth = 340;
        };
    }

    private BookModel? Own => books as BookModel;
    /// <summary>For the pictures and the test.</summary>
    internal BookEditorView? Editor => editor;

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        books = (PlaybookModel)args.Parameter;
        run = new RunView(books);
        Result.Children.Add(run);
        Picker.Chosen += books.Aim;
        Root.IsOn = main.Model.Playbooks.AsRoot;
        RootRow.Visibility = books is AnsibleModel ? Visibility.Visible : Visibility.Collapsed;
        books.PropertyChanged += Changed;
        showsRun = books is AnsibleModel || books.Run is { IsOver: false };
        shownRun = books.Run?.Id;
        Show();
    }

    public void Redraw()
    {
        shownBook = shownInputs = null;
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args) => books.PropertyChanged -= Changed;

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        // What just began is what one wants to see.
        if (books.Run?.Id != shownRun) { shownRun = books.Run?.Id; if (books.Run is { IsOver: false }) showsRun = true; }
        if (args.PropertyName == nameof(BookModel.Values)) Enable(); else Show();
    }

    public void ShowRun()
    {
        showsRun = true;
        Show();
    }

    private void Show()
    {
        var playbook = books.Playbook;
        var changing = Own?.Editor;
        Columns.Visibility = changing is null ? Visibility.Visible : Visibility.Collapsed;
        EditorPlace.Visibility = CancelButton.Visibility = SaveButton.Visibility = changing is null ? Visibility.Collapsed : Visibility.Visible;
        EditButton.Visibility = changing is null && Own?.Book is not null ? Visibility.Visible : Visibility.Collapsed;
        MoreButton.Visibility = changing is null && Own?.Book is not null ? Visibility.Visible : Visibility.Collapsed;
        DeleteItem.Visibility = Own?.Book is { Own: true } ? Visibility.Visible : Visibility.Collapsed;
        if (changing is not null) { ShowEditor(changing); return; }
        if (editor is not null) { EditorPlace.Children.Clear(); editor = null; }

        Header.Say((playbook?.Heading ?? "This playbook is gone", playbook?.About is { Length: > 0 } about ? about : ""));
        var now = books.Run;
        var isAnsible = books is AnsibleModel;
        Views.Visibility = !isAnsible && now is not null ? Visibility.Visible : Visibility.Collapsed;
        RunItem.Text = now?.IsOver == false ? "This run" : "Last run";
        filling = true;
        ViewBar.SelectedItem = ViewBar.Items[showsRun && now is not null ? 1 : 0];
        filling = false;
        var results = now is not null && (showsRun || isAnsible);
        Result.Visibility = results ? Visibility.Visible : Visibility.Collapsed;
        Path.Visibility = results || isAnsible ? Visibility.Collapsed : Visibility.Visible;
        var wrong = Own?.Book?.Error is { Length: > 0 } said ? said : playbook?.Error ?? "";
        var isBroken = Own?.Book is { IsBroken: true };
        if (isBroken) EditButton.Visibility = Visibility.Collapsed;
        RepairButton.Visibility = isBroken ? Visibility.Visible : Visibility.Collapsed;
        Never.Visibility = isAnsible && now is null || wrong.Length > 0 && !results ? Visibility.Visible : Visibility.Collapsed;
        (NeverTitle.Text, NeverText.Text) = wrong.Length > 0 ? ("It cannot be run like this", wrong) : ("Not run yet", "Try it without changes first. You see what it would do on every server.");
        if (results) run.Show(); else ShowPath();
        ShowGo();
    }

    // The path

    private void ShowPath()
    {
        if (Own?.Book is not { } book) { Path.Children.Clear(); shownBook = null; return; }
        if (shownBook == book.Path + book.Digest) return;
        shownBook = book.Path + book.Digest;
        Path.Children.Clear();
        for (var i = 0; i < book.Steps.Count; i++) Path.Children.Add(Step(book.Steps[i], i + 1, isLast: i == book.Steps.Count - 1));
    }

    private Grid Step(BookStep step, int number, bool isLast)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 2, Children = { new TextBlock { Text = step.Name, Style = Paint.Style("Name") }, new TextBlock { Text = step.Summary ?? "", Style = Paint.Style("Reading"), MaxLines = 2, TextTrimming = TextTrimming.CharacterEllipsis } } };
        var undo = new TextBlock { Text = step.Undo == true ? "Can be undone" : "", Style = Paint.Style("Quiet"), VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(words, 1);
        Grid.SetColumn(undo, 2);
        var row = StepRow.Base(step.Kind, isLast);
        row.Children.Add(words);
        row.Children.Add(undo);
        AutomationProperties.SetName(row, $"Step {number}: {step.Name}. {step.Summary}. {undo.Text}");
        return row;
    }

    // Where, with what, and go

    private void ShowGo()
    {
        Picker.More = Own?.Book is { } book ? BookWords.Order(book.Rollout).Split(". ")[0] : "";
        Picker.Now = books.Targets;
        ShowInputs();
        Enable();
    }

    private void ShowInputs()
    {
        if (Own?.Book is not { } book) { Inputs.Children.Clear(); shownInputs = null; return; }
        if (shownInputs == book.Path + book.Digest) return;
        shownInputs = book.Path + book.Digest;
        Inputs.Children.Clear();
        foreach (var input in book.Inputs)
        {
            Inputs.Children.Add(new TextBlock { Text = input.Heading, Style = Paint.Style("FieldName"), Margin = new Thickness(0, 26, 0, 10) });
            if (input.Secret.Length > 0)
            {
                Inputs.Children.Add(new Border { Style = Paint.Style("FieldBox"), Child = new TextBlock { Text = $"“{input.Secret}” from Fleet’s secrets", Style = Paint.Style("Reading") } });
                continue;
            }
            var now = Own.Values.GetValueOrDefault(input.Name, "");
            void Type(string value) => Own.Type(input.Name, value);
            Inputs.Children.Add(input.Choices.Count > 0 ? Fields.Choice([.. input.Choices.Select(c => new OfferChoice { Id = c, Title = Fields.Capital(c) })], now, Type, input.Heading, stretch: true) : Fields.Text(now, Type, input.Heading));
            if (input.About.Length > 0) Inputs.Children.Add(new TextBlock { Text = input.About, Style = Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None, Margin = new Thickness(0, 7, 0, 0) });
        }
    }

    private void Enable()
    {
        var going = books.Run is { IsOver: false } && books.Run.State != "waiting";
        StopButton.Visibility = going ? Visibility.Visible : Visibility.Collapsed;
        RunButton.Visibility = TryButton.Visibility = going ? Visibility.Collapsed : Visibility.Visible;
        var missing = Own is not null ? Own.Missing : books.Targets.Count == 0 ? "Choose the servers first" : null;
        RunButton.IsEnabled = TryButton.IsEnabled = missing is null;
        MissingText.Text = going ? "" : missing ?? "";
        MissingText.Visibility = MissingText.Text.Length > 0 && string.IsNullOrEmpty(books.Playbook?.Error) ? Visibility.Visible : Visibility.Collapsed;
    }

    private void ChooseView(SelectorBar sender, SelectorBarSelectionChangedEventArgs args)
    {
        if (filling) return;
        showsRun = ViewBar.Items.IndexOf(sender.SelectedItem) == 1;
        Show();
    }

    private Task<bool> Confirm(string why) => main.Confirm("Run this playbook?", why, "Run it");
    private void Try(object sender, RoutedEventArgs args) => Start(true);
    private void Run(object sender, RoutedEventArgs args) => Start(false);
    private void Start(bool trial) { shownRun = null; books.Start(trial, Confirm); }
    private void Stop(object sender, RoutedEventArgs args) => books.Stop();
    private void ToggleRoot(object sender, RoutedEventArgs args) => main.Model.Playbooks.AsRoot = Root.IsOn;

    // Changing it

    private void ShowEditor(BookEditor changing)
    {
        Header.Say((changing.Title.Trim().Length > 0 ? changing.Title.Trim() : "New playbook", "Add the steps in the order they should happen."));
        if (editor?.Editor != changing)
        {
            EditorPlace.Children.Clear();
            EditorPlace.Children.Add(editor = new BookEditorView(Own!, changing));
            editor.Renamed += () => Header.Title = changing.Title.Trim().Length > 0 ? changing.Title.Trim() : "New playbook";
        }
        else editor.Refresh();
    }

    private void Edit(object sender, RoutedEventArgs args) { Own?.Edit(); Scroller.ChangeView(null, 0, null); }

    private async void Save(object sender, RoutedEventArgs args)
    {
        if (Own?.Editor is null) return;
        SaveButton.IsEnabled = false;
        try { if (await Own!.Save(main.Confirm)) main.Model.Notice = new("Saved"); else editor?.ShowProblems(); }
        finally { SaveButton.IsEnabled = true; }
    }

    private async void Cancel(object sender, RoutedEventArgs args)
    {
        if (Own?.Editor is not { } changing) return;
        if (changing.IsChanged && !await main.Confirm("Throw your changes away?", "The playbook is again as it was before you began.", "Throw them away")) return;
        Own.Discard();
    }

    /// <summary>The file as it is, for those who want to see or write it themselves.</summary>
    private async void ShowFile(object sender, RoutedEventArgs args) { if (Own?.Book is { } book) await main.EditText(book.Name, book.Text, book.Error, text => Own.Save(book, text)); }

    private async void Delete(object sender, RoutedEventArgs args)
    {
        if (Own?.Book is not { } book || !await main.Confirm($"Delete “{book.Heading}”?", "The playbook is gone for good. What it did on your servers stays.", "Delete")) return;
        Own.Delete();
        main.Go("playbooks");
    }
}
